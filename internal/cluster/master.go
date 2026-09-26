package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"achilles/internal/bench"
	"achilles/internal/config"
	"achilles/internal/hist"
	"achilles/internal/result"
	"achilles/internal/units"
)

// Master coordinates a distributed run. It does no I/O of its own: every
// worker lives on a node, exactly as in iozone's cluster mode. To include
// the master's own machine in the test, list it in the cluster file.
type Master struct {
	Cfg      *config.Config
	Entries  []Entry       // one entry per worker, in cluster-file order
	Bind     string        // listen address, default all interfaces
	Port     int           // control port
	Host     string        // how agents should reach this master
	Launcher string        // remote shell; empty means $RSH then ssh
	NoLaunch bool          // agents are started by hand
	Timeout  time.Duration // how long to wait for agents to join
	Log      func(string)  // progress lines, may be nil

	ln         net.Listener
	port       int  // the port actually bound, which Port 0 makes the OS choose
	portIsAuto bool // set by tests that want an OS-assigned port
	token      string
	nodes      []*node
	seq        int
	closed     atomic.Bool
	mu         sync.Mutex
}

// node is one agent process: all the workers of one host.
type node struct {
	name    string // host as written in the cluster file
	entries []Entry
	baseID  int   // cluster-wide id of this node's first worker
	globals []int // cluster-wide id of each of this node's workers
	conn    *conn
	info    NodeInfo

	ready  chan int
	done   chan int
	result chan *Msg
	fail   chan error
	dead   chan struct{}

	launch    *exec.Cmd
	launchOut *lockedBuffer
	cancel    context.CancelFunc
}

// lockedBuffer collects a launcher's output while it may still be writing.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(l.b.String())
}

func (m *Master) logf(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

// Nodes returns what each node reported about itself, for the report.
func (m *Master) Nodes() []NodeInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]NodeInfo, 0, len(m.nodes))
	for _, n := range m.nodes {
		out = append(out, n.info)
	}
	return out
}

// Workers is the total number of workers across the cluster.
func (m *Master) Workers() int { return len(m.Entries) }

// Start brings the cluster up: listen, launch agents, wait for every one of
// them to join, measure clock offsets and send each its configuration.
func (m *Master) Start() error {
	if err := m.listen(); err != nil {
		return err
	}
	if err := m.Accept(); err != nil {
		m.Close()
		return err
	}
	return nil
}

// listen binds the control port and works out the cluster's shape. It is
// separate from Accept so a caller can learn the address (with Port 0, an
// OS-assigned one) and the run token before any agent is started.
func (m *Master) listen() error {
	if len(m.Entries) == 0 {
		return errors.New("no cluster entries")
	}
	if m.Timeout <= 0 {
		m.Timeout = 120 * time.Second
	}
	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		return fmt.Errorf("run token: %w", err)
	}
	m.token = hex.EncodeToString(tok)

	bind := m.Bind
	if bind == "" {
		bind = "0.0.0.0"
	}
	port := m.Port
	if port == 0 && !m.portIsAuto {
		port = DefaultPort
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("listening on %s port %d: %w (is another run already using it? set --cluster-port)", bind, port, err)
	}
	m.ln = ln
	m.port = ln.Addr().(*net.TCPAddr).Port

	host := m.Host
	if host == "" {
		if host, err = os.Hostname(); err != nil || host == "" {
			m.ln.Close()
			return fmt.Errorf("cannot determine this machine's name for the agents; pass --cluster-host")
		}
	}
	m.Host = host

	groups := GroupByHost(m.Entries)
	base := 0
	for _, g := range groups {
		n := &node{
			name: g[0].Host, entries: g, baseID: base,
			ready: make(chan int, 4), done: make(chan int, 4),
			result: make(chan *Msg, 4), fail: make(chan error, 4),
			dead: make(chan struct{}),
		}
		base += len(g)
		m.nodes = append(m.nodes, n)
	}
	// Worker ids follow cluster-file order, so worker 3 is always the
	// fourth line of the file whatever host it is on.
	for i, e := range m.Entries {
		for _, n := range m.nodes {
			if n.name == e.Host {
				n.globals = append(n.globals, i)
				break
			}
		}
	}
	return nil
}

// Addr is the address agents should be pointed at.
func (m *Master) Addr() string {
	return net.JoinHostPort(m.Host, strconv.Itoa(m.port))
}

// Token is the per-run secret an agent must present to join.
func (m *Master) Token() string { return m.token }

// Accept launches the agents (unless NoLaunch), waits for all of them and
// configures them. listen must have been called first.
func (m *Master) Accept() error {
	if m.ln == nil {
		return errors.New("Accept called before listen")
	}
	if !m.NoLaunch && isLoopback(m.Host) && hasRemoteHost(m.Entries) {
		m.logf("warning: agents are told to connect to %q, which is this machine's loopback name; remote nodes will not reach it. Pass --cluster-host with a name or address they can resolve.", m.Host)
	}
	m.logf("%d workers on %d node(s), listening on %s",
		len(m.Entries), len(m.nodes), m.Addr())

	if !m.NoLaunch {
		for i, n := range m.nodes {
			if err := m.launch(n, i); err != nil {
				return err
			}
		}
	} else if m.Log != nil {
		m.logf("not launching agents; start one per node with:")
		for i, n := range m.nodes {
			m.logf("    %s agent --master %s --token %s --tag %d   # on %s (%d worker(s))",
				n.entries[0].Exec, m.Addr(), m.token, i, n.name, len(n.entries))
		}
	}

	if err := m.waitForJoins(); err != nil {
		return err
	}
	return m.sendSetup()
}

// shortDur prints a duration at a scale a reader can use: a LAN round trip
// is tens of microseconds, and "0.0 ms" tells nobody anything.
func shortDur(ns int64) string {
	switch d := time.Duration(ns); {
	case d < time.Microsecond:
		return fmt.Sprintf("%dns", ns)
	case d < time.Millisecond:
		return fmt.Sprintf("%.0fus", float64(ns)/1e3)
	case d < time.Second:
		return fmt.Sprintf("%.2fms", float64(ns)/1e6)
	default:
		return fmt.Sprintf("%.2fs", float64(ns)/1e9)
	}
}

func signedDur(ns int64) string {
	if ns < 0 {
		return "-" + shortDur(-ns)
	}
	return "+" + shortDur(ns)
}

func isLoopback(host string) bool {
	h := strings.ToLower(host)
	if h == "localhost" || strings.HasPrefix(h, "localhost.") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func hasRemoteHost(entries []Entry) bool {
	for _, e := range entries {
		if !isLoopback(hostOnly(e.Host)) {
			return true
		}
	}
	return false
}

func hostOnly(h string) string {
	if i := strings.LastIndexByte(h, '@'); i >= 0 {
		return h[i+1:]
	}
	return h
}

// launch starts one agent over the remote shell. iozone used rsh and
// honoured $RSH; ssh is the default here, and $RSH still wins if set.
func (m *Master) launch(n *node, idx int) error {
	shell := m.Launcher
	if shell == "" {
		shell = os.Getenv("RSH")
	}
	if shell == "" {
		shell = "ssh"
	}
	parts := strings.Fields(shell)
	if len(parts) == 0 {
		return fmt.Errorf("empty remote shell command")
	}
	if _, err := exec.LookPath(parts[0]); err != nil {
		return fmt.Errorf("remote shell %q not found: %w (set RSH, --launcher, or use --cluster-no-launch)", parts[0], err)
	}
	remote := fmt.Sprintf("%s agent --master %s --token %s --tag %d --workdir %s",
		shellQuote(n.entries[0].Exec), shellQuote(m.Addr()),
		shellQuote(m.token), idx, shellQuote(n.entries[0].WorkDir))

	args := append(parts[1:], n.name)
	// -n keeps ssh from consuming the master's stdin, which would eat a
	// Ctrl-C and leave agents running: exactly the orphan problem iozone
	// clusters were known for.
	if parts[0] == "ssh" || strings.HasSuffix(parts[0], "/ssh") {
		args = append(parts[1:], "-n", "-o", "BatchMode=yes", n.name)
	}
	args = append(args, remote)

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, parts[0], args...)
	out := new(lockedBuffer)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("launching agent on %s: %w", n.name, err)
	}
	n.launch, n.launchOut, n.cancel = cmd, out, cancel
	go func() {
		_ = cmd.Wait()
		close(n.dead)
	}()
	m.logf("launched agent on %s (%d worker(s))", n.name, len(n.entries))
	return nil
}

// shellQuote makes a value safe inside the single-quoted remote command.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r == '/' || r == '.' || r == '-' || r == '_' || r == ':' || r == '@' ||
			r == '\\' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// waitForJoins accepts one connection per node and matches it to the entry
// its tag names.
func (m *Master) waitForJoins() error {
	type accepted struct {
		c   *conn
		msg *Msg
		err error
	}
	incoming := make(chan accepted)
	stopAccept := make(chan struct{})
	go func() {
		for {
			c, err := m.ln.Accept()
			select {
			case <-stopAccept:
				if c != nil {
					c.Close()
				}
				return
			default:
			}
			if err != nil {
				select {
				case incoming <- accepted{err: err}:
				case <-stopAccept:
				}
				return
			}
			go func(c net.Conn) {
				k := newConn(c)
				msg, err := k.Recv(30 * time.Second)
				select {
				case incoming <- accepted{c: k, msg: msg, err: err}:
				case <-stopAccept:
					k.Close()
				}
			}(c)
		}
	}()
	defer close(stopAccept)

	deadline := time.After(m.Timeout)
	joined := 0
	for joined < len(m.nodes) {
		select {
		case a := <-incoming:
			if a.err != nil {
				if a.c != nil {
					a.c.Close()
				}
				m.logf("warning: rejected a connection: %v", a.err)
				continue
			}
			n, err := m.acceptJoin(a.c, a.msg)
			if err != nil {
				m.logf("warning: %v", err)
				_ = a.c.Send(&Msg{Kind: KindTerminate, Error: err.Error()})
				a.c.Close()
				continue
			}
			joined++
			m.logf("joined %s (%s, %s, achilles %s): %d worker(s), rtt %s, clock %s",
				n.name, n.info.Host, n.info.Platform, n.info.Version, len(n.entries),
				shortDur(n.info.RTTNs), signedDur(n.info.ClockSkewNs))
		case <-deadline:
			return m.joinTimeout()
		}
	}
	return nil
}

func (m *Master) joinTimeout() error {
	var missing []string
	for _, n := range m.nodes {
		if n.conn != nil {
			continue
		}
		what := n.name
		if n.launchOut != nil {
			if s := n.launchOut.String(); s != "" {
				what += ": " + firstLines(s, 4)
			} else if n.launch != nil {
				select {
				case <-n.dead:
					what += ": the remote command exited without connecting"
				default:
					what += ": the remote command is still running but has not connected"
				}
			}
		}
		missing = append(missing, what)
	}
	return fmt.Errorf("timed out after %s waiting for agents to join:\n  %s",
		m.Timeout, strings.Join(missing, "\n  "))
}

func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = append(lines[:n], "...")
	}
	return strings.Join(lines, "\n    ")
}

// acceptJoin validates one agent and completes its handshake.
func (m *Master) acceptJoin(c *conn, msg *Msg) (*node, error) {
	if msg.Kind != KindJoin {
		return nil, fmt.Errorf("first message from %s was %q, not a join", c.RemoteAddr(), msg.Kind)
	}
	if msg.Proto != Proto {
		return nil, fmt.Errorf("agent %s speaks protocol %d, this master speaks %d: install the same achilles build everywhere",
			msg.Host, msg.Proto, Proto)
	}
	if msg.Token != m.token {
		return nil, fmt.Errorf("agent %s presented the wrong run token: it belongs to a different run", msg.Host)
	}
	idx := msg.NodeIndex
	if idx < 0 || idx >= len(m.nodes) {
		return nil, fmt.Errorf("agent %s sent an out-of-range node index %d", msg.Host, idx)
	}
	n := m.nodes[idx]
	if n.conn != nil {
		return nil, fmt.Errorf("two agents claim to be node %d (%s)", idx, n.name)
	}
	n.conn = c
	n.info = NodeInfo{
		Name: n.name, Host: msg.Host, Platform: msg.Platform,
		Version: msg.Version, Workers: len(n.entries),
	}
	if err := c.Send(&Msg{
		Kind: KindHello, WorkerID: n.baseID, NumWorkers: len(m.Entries), Proto: Proto,
	}); err != nil {
		return nil, fmt.Errorf("greeting agent %s: %w", msg.Host, err)
	}
	skew, rtt, err := m.measureClock(c)
	if err != nil {
		return nil, fmt.Errorf("measuring clock offset to %s: %w", msg.Host, err)
	}
	n.info.ClockSkewNs, n.info.RTTNs = skew, rtt
	go m.readLoop(n)
	return n, nil
}

// measureClock estimates the agent's clock offset the way NTP does: several
// probes, keep the one with the smallest round trip, assume the delay is
// symmetric. This replaces iozone's separate PIT time server.
func (m *Master) measureClock(c *conn) (skewNs, rttNs int64, err error) {
	const probes = 7
	best := int64(-1)
	for i := 0; i < probes; i++ {
		t0 := time.Now()
		if err = c.Send(&Msg{Kind: KindPing, MasterNs: t0.UnixNano()}); err != nil {
			return 0, 0, err
		}
		msg, err := c.Recv(15 * time.Second)
		if err != nil {
			return 0, 0, err
		}
		t3 := time.Now()
		if msg.Kind != KindPong {
			return 0, 0, fmt.Errorf("expected a pong, got %q", msg.Kind)
		}
		rtt := t3.Sub(t0).Nanoseconds()
		if best < 0 || rtt < best {
			best = rtt
			// offset = agent time at its reply - master time at the midpoint
			mid := t0.UnixNano() + rtt/2
			skewNs = msg.AgentNs - mid
		}
	}
	return skewNs, best, nil
}

// readLoop fans one node's messages out to the per-test channels.
func (m *Master) readLoop(n *node) {
	for {
		msg, err := n.conn.Recv(0)
		if err != nil {
			select {
			case n.fail <- fmt.Errorf("node %s: connection lost: %w", n.name, err):
			default:
			}
			return
		}
		if msg.Node != nil {
			m.absorbNode(n, msg.Node)
		}
		switch msg.Kind {
		case KindReady:
			select {
			case n.ready <- msg.Seq:
			default:
			}
		case KindDone:
			select {
			case n.done <- msg.Seq:
			default:
			}
		case KindResult:
			select {
			case n.result <- msg:
			default:
			}
		case KindFailed:
			select {
			case n.fail <- fmt.Errorf("node %s: %s", n.name, msg.Error):
			default:
			}
		case KindPing:
			_ = n.conn.Send(&Msg{Kind: KindPong, MasterNs: msg.MasterNs, AgentNs: time.Now().UnixNano()})
		}
	}
}

// sendSetup gives every agent its configuration and file assignments.
func (m *Master) sendSetup() error {
	cfgJSON, err := m.Cfg.MarshalPortable()
	if err != nil {
		return fmt.Errorf("encoding configuration for agents: %w", err)
	}
	for _, n := range m.nodes {
		files := make([]string, 0, len(n.entries))
		for _, e := range n.entries {
			files = append(files, e.File) // empty means "derive from the work dir"
		}
		if !allSet(files) {
			files = nil // fall back to achilles.DUMMY.N in the work dir
		}
		setup := &Setup{
			Config: cfgJSON, Files: files, WorkDir: n.entries[0].WorkDir,
			Workers: len(n.entries), SeedBase: uint64(n.baseID),
		}
		if err := n.conn.Send(&Msg{Kind: KindSetup, Setup: setup}); err != nil {
			return fmt.Errorf("sending setup to %s: %w", n.name, err)
		}
	}
	// Wait for every node to confirm it can actually run: a bad work
	// directory or an unreadable path then fails here, before any node has
	// started a test, rather than half way through the run.
	if err := m.awaitAll(m.nodes, setupSeq, func(n *node) <-chan int { return n.ready }, m.Timeout, "accept the configuration for"); err != nil {
		return err
	}
	m.logf("all %d node(s) ready", len(m.nodes))
	return nil
}

// allSet reports whether the cluster file named a file for every worker on
// this node; a partial set is ambiguous, so it counts as none.
func allSet(v []string) bool {
	for _, s := range v {
		if s == "" {
			return false
		}
	}
	return len(v) > 0
}

// RunTest runs one throughput test with the first `workers` entries of the
// cluster file and merges the results into the same shape a local run
// produces. Ramping -l..-u across a cluster adds nodes in file order.
func (m *Master) RunTest(metric string, workers int, fileSize, recSize int64) (*result.ThroughputTest, error) {
	if workers < 1 || workers > len(m.Entries) {
		return nil, fmt.Errorf("asked for %d workers; the cluster file lists %d", workers, len(m.Entries))
	}
	m.seq++
	seq := m.seq

	active := m.activeNodes(workers)
	if len(active) == 0 {
		return nil, fmt.Errorf("no nodes have workers for a %d-worker test", workers)
	}
	for _, n := range active {
		spec := &TestSpec{Metric: metric, FileSize: fileSize, RecordSize: recSize, Workers: m.nodeWorkers(n, workers)}
		if err := n.conn.Send(&Msg{Kind: KindPrepare, Seq: seq, Test: spec}); err != nil {
			if m.closed.Load() {
				return nil, bench.ErrInterrupted
			}
			return nil, fmt.Errorf("node %s: %w", n.name, err)
		}
	}
	if err := m.awaitAll(active, seq, func(n *node) <-chan int { return n.ready }, m.Timeout, "set up for"); err != nil {
		return nil, err
	}

	// Every node is at the barrier: release them together.
	start := time.Now()
	for _, n := range active {
		if err := n.conn.Send(&Msg{Kind: KindGo, Seq: seq}); err != nil {
			if m.closed.Load() {
				return nil, bench.ErrInterrupted
			}
			return nil, fmt.Errorf("node %s: %w", n.name, err)
		}
	}

	// Stonewall: the first worker anywhere to finish freezes the rest.
	stonewallDone := make(chan struct{})
	go m.stonewallWatch(active, seq, stonewallDone)
	defer close(stonewallDone)

	msgs, err := m.collectResults(active, seq)
	if err != nil {
		return nil, err
	}
	elapsed := time.Since(start).Nanoseconds()
	return m.merge(active, metric, workers, fileSize, recSize, elapsed, msgs)
}

// nodeWorkers is how many of a node's workers take part in a test that uses
// the first `workers` lines of the cluster file.
func (m *Master) nodeWorkers(n *node, workers int) int {
	count := 0
	for _, id := range n.globals {
		if id < workers {
			count++
		}
	}
	return count
}

// activeNodes lists the nodes with at least one worker in this test.
func (m *Master) activeNodes(workers int) []*node {
	var out []*node
	for _, n := range m.nodes {
		if m.nodeWorkers(n, workers) > 0 {
			out = append(out, n)
		}
	}
	return out
}

// stonewallWatch waits for the first node to report a finished worker, then
// tells every other node to freeze its measurement.
func (m *Master) stonewallWatch(active []*node, seq int, quit <-chan struct{}) {
	if !m.Cfg.Stonewall {
		return
	}
	cases := make(chan int, len(active))
	stop := make(chan struct{})
	defer close(stop)
	for _, n := range active {
		go func(n *node) {
			for {
				select {
				case s := <-n.done:
					if s == seq {
						select {
						case cases <- seq:
						default:
						}
						return
					}
				case <-stop:
					return
				}
			}
		}(n)
	}
	select {
	case <-cases:
		for _, n := range active {
			_ = n.conn.Send(&Msg{Kind: KindStonewall, Seq: seq})
		}
	case <-quit:
	}
}

// awaitAll waits for one signal per node on the channel pick returns.
func (m *Master) awaitAll(active []*node, seq int, pick func(*node) <-chan int, timeout time.Duration, what string) error {
	deadline := time.After(timeout)
	for _, n := range active {
		ch := pick(n)
		for {
			select {
			case got := <-ch:
				if got != seq {
					continue // a stale signal from an abandoned test
				}
			case err := <-n.fail:
				if m.closed.Load() {
					return bench.ErrInterrupted
				}
				return err
			case <-deadline:
				return fmt.Errorf("timed out after %s waiting for %s to %s test %d", timeout, n.name, what, seq)
			}
			break
		}
	}
	return nil
}

// collectResults waits for every node's per-worker results.
func (m *Master) collectResults(active []*node, seq int) ([]*Msg, error) {
	out := make([]*Msg, len(active))
	// A test can legitimately run for a long time, so results get a
	// generous window: the node is known to be alive because a lost
	// connection arrives on n.fail immediately.
	deadline := time.After(24 * time.Hour)
	for i, n := range active {
		for {
			select {
			case msg := <-n.result:
				if msg.Seq != seq {
					continue
				}
				out[i] = msg
			case err := <-n.fail:
				if m.closed.Load() {
					return nil, bench.ErrInterrupted
				}
				return nil, err
			case <-deadline:
				return nil, fmt.Errorf("node %s never returned results for test %d", n.name, seq)
			}
			break
		}
	}
	return out, nil
}

// merge turns per-node results into one ThroughputTest, numbering workers
// across the cluster and merging latency histograms from raw buckets.
func (m *Master) merge(active []*node, metric string, workers int, fileSize, recSize, parentNs int64, msgs []*Msg) (*result.ThroughputTest, error) {
	tt := &result.ThroughputTest{
		Metric: metric, Workers: workers, FileSize: fileSize,
		RecordSize: recSize, ParentNs: parentNs,
	}
	lat := hist.New()
	var counted, cpu int64
	tt.MinBps, tt.MinXferBytes = 0, int64(1)<<62
	first := true
	for i, msg := range msgs {
		n := active[i]
		want := m.nodeWorkers(n, workers)
		if got := len(msg.Workers); got != want {
			return nil, fmt.Errorf("node %s returned %d worker results, expected %d", n.name, got, want)
		}
		for j, w := range msg.Workers {
			w.ID = n.globals[j]
			w.Node = n.name
			tt.WorkerDetail = append(tt.WorkerDetail, w)
			tt.ChildrenBps += w.Throughput
			if first || w.Throughput < tt.MinBps {
				tt.MinBps = w.Throughput
			}
			if w.Throughput > tt.MaxBps {
				tt.MaxBps = w.Throughput
			}
			if w.Bytes < tt.MinXferBytes {
				tt.MinXferBytes = w.Bytes
			}
			first = false
			counted += w.Bytes
			cpu += w.CPUUserNs + w.CPUSysNs
		}
		if msg.Latency != nil {
			h, err := msg.Latency.Decode()
			if err != nil {
				return nil, fmt.Errorf("node %s: %w", n.name, err)
			}
			lat.Merge(h)
		}
	}
	sort.Slice(tt.WorkerDetail, func(a, b int) bool { return tt.WorkerDetail[a].ID < tt.WorkerDetail[b].ID })
	if n := len(tt.WorkerDetail); n > 0 {
		tt.AvgBps = tt.ChildrenBps / float64(n)
	}
	// The master's wall time includes one network hop for the release and
	// one for the last result. Subtracting the worst one-way estimate keeps
	// "wall clock" from charging the network to the storage.
	if adj := parentNs - m.worstOneWayNs(); adj > 0 {
		tt.ParentNs = adj
	}
	if tt.ParentNs > 0 {
		tt.ParentBps = float64(counted) / (float64(tt.ParentNs) / 1e9)
		tt.CPUUtil = float64(cpu) / float64(tt.ParentNs)
	}
	if m.Cfg.Latency && lat.Count() > 0 {
		tt.Latency = lat.Summarize(m.Cfg.Histograms)
	}
	tt.Warnings = m.diagnose(tt)
	return tt, nil
}

// absorbNode merges what a node says about itself into what the master
// already knows. The master owns the cluster-file name and the measured
// clock offset; everything else comes from the node, which is the only
// thing that can see its own filesystem and hardware.
func (m *Master) absorbNode(n *node, in *result.Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keep := n.info
	n.info = *in
	n.info.Name = keep.Name
	n.info.ClockSkewNs, n.info.RTTNs = keep.ClockSkewNs, keep.RTTNs
	n.info.Workers = len(n.entries)
	if n.info.Host == "" {
		n.info.Host = keep.Host
	}
	if n.info.Version == "" {
		n.info.Version = keep.Version
	}
	if n.info.Platform == "" {
		n.info.Platform = keep.Platform
	}
}

func (m *Master) worstOneWayNs() int64 {
	var worst int64
	for _, n := range m.nodes {
		if n.info.RTTNs/2 > worst {
			worst = n.info.RTTNs / 2
		}
	}
	return worst
}

// diagnose reports the cluster-specific traps: uneven nodes, clock skew
// large enough to matter, and stonewalls that fell too early.
func (m *Master) diagnose(tt *result.ThroughputTest) []string {
	var w []string
	var stonewalled int
	for _, d := range tt.WorkerDetail {
		if d.Stonewalled && d.Completion < 0.5 {
			stonewalled++
		}
	}
	if stonewalled > 0 {
		w = append(w, fmt.Sprintf("stonewall: %d of %d workers were under half done when the first finished, so this measures the fastest node rather than the cluster. Use -x, or give slower nodes fewer workers.",
			stonewalled, len(tt.WorkerDetail)))
	}
	byNode := map[string]float64{}
	for _, d := range tt.WorkerDetail {
		byNode[d.Node] += d.Throughput
	}
	if len(byNode) > 1 {
		var lo, hi float64
		var loName, hiName string
		for name, v := range byNode {
			if loName == "" || v < lo {
				lo, loName = v, name
			}
			if v > hi {
				hi, hiName = v, name
			}
		}
		if lo > 0 && hi/lo >= 2 {
			w = append(w, fmt.Sprintf("node spread %.1fx (%s %s vs %s %s): the aggregate hides a slow node",
				hi/lo, hiName, units.Rate(hi), loName, units.Rate(lo)))
		}
	}
	for _, n := range m.nodes {
		if skew := n.info.ClockSkewNs; skew > int64(time.Second) || skew < -int64(time.Second) {
			w = append(w, fmt.Sprintf("%s clock differs from the master by %s; each node times its own work locally so the rates are unaffected, but timestamps will not line up",
				n.name, signedDur(skew)))
		}
	}
	return w
}

// Close tells every agent to shut down and releases the listener. It is safe
// to call more than once, and it is what keeps a Ctrl-C from leaving orphan
// agents behind on the nodes.
func (m *Master) Close() {
	m.mu.Lock()
	if m.closed.Swap(true) {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	for _, n := range m.nodes {
		if n.conn != nil {
			_ = n.conn.Send(&Msg{Kind: KindTerminate})
		}
	}
	// Give agents a moment to exit cleanly before pulling the connections.
	deadline := time.After(5 * time.Second)
	for _, n := range m.nodes {
		if n.launch == nil {
			continue
		}
		select {
		case <-n.dead:
		case <-deadline:
		}
	}
	for _, n := range m.nodes {
		if n.conn != nil {
			n.conn.Close()
		}
		if n.cancel != nil {
			n.cancel()
		}
	}
	if m.ln != nil {
		m.ln.Close()
	}
}
