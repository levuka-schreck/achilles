package cluster

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"achilles/internal/bench"
	"achilles/internal/config"
	"achilles/internal/sysinfo"
)

// Agent is the worker side of a cluster run. It connects to the master,
// takes its configuration from it, and runs the tests it is told to run.
//
// Agents dial out, so a node needs no inbound port and no listening service:
// nothing is left running after the benchmark finishes.
type Agent struct {
	Master    string // host:port
	Token     string // run token from the master
	NodeIndex int    // which cluster-file node this process is
	WorkDir   string // where to run, when the master does not say
	Version   string // this build's version, checked against the master's
	Log       func(string)

	conn    *conn
	runner  *bench.ClusterRunner
	cfg     *config.Config
	workDir string // absolute, after setup

	// Channels fed by the read loop.
	setupCh chan *Setup
	prepCh  chan *Msg
	goCh    chan int
	txCh    chan *Msg
	quit    chan struct{}
	rxErr   chan error

	// wall is the stonewall flag of the test in flight, if any.
	wallMu sync.Mutex
	wallAt int
	wall   *atomic.Bool

	closeOnce sync.Once
}

func (a *Agent) logf(format string, v ...any) {
	if a.Log != nil {
		a.Log(fmt.Sprintf(format, v...))
	}
}

// Run connects to the master and serves tests until the master says to stop
// or the connection drops. A clean shutdown returns nil.
func (a *Agent) Run() error {
	if a.Master == "" {
		return errors.New("no master address (pass --master HOST:PORT)")
	}
	c, err := net.DialTimeout("tcp", a.Master, 30*time.Second)
	if err != nil {
		return fmt.Errorf("connecting to master at %s: %w", a.Master, err)
	}
	if tc, ok := c.(*net.TCPConn); ok {
		// Control messages are small and latency matters for the stonewall.
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
	a.conn = newConn(c)
	defer a.close()

	a.setupCh = make(chan *Setup, 1)
	a.prepCh = make(chan *Msg, 4)
	a.goCh = make(chan int, 4)
	a.txCh = make(chan *Msg, 16)
	a.quit = make(chan struct{})
	a.rxErr = make(chan error, 1)

	host, _ := os.Hostname()
	if err := a.conn.Send(&Msg{
		Kind: KindJoin, Proto: Proto, Version: a.Version, Host: host,
		Platform: runtime.GOOS + "-" + runtime.GOARCH,
		Token:    a.Token, NodeIndex: a.NodeIndex,
	}); err != nil {
		return fmt.Errorf("joining: %w", err)
	}
	hello, err := a.conn.Recv(60 * time.Second)
	if err != nil {
		return fmt.Errorf("waiting for the master's greeting: %w", err)
	}
	if hello.Kind == KindTerminate {
		return fmt.Errorf("master refused this agent: %s", hello.Error)
	}
	if hello.Kind != KindHello {
		return fmt.Errorf("expected a greeting from the master, got %q", hello.Kind)
	}
	a.logf("joined master %s as node %d (worker ids from %d of %d)",
		a.Master, a.NodeIndex, hello.WorkerID, hello.NumWorkers)

	go a.readLoop()
	go a.writeLoop()

	select {
	case setup := <-a.setupCh:
		if err := a.applySetup(setup); err != nil {
			a.sendNow(&Msg{Kind: KindFailed, Error: err.Error()})
			return err
		}
	case err := <-a.rxErr:
		return err
	case <-a.quit:
		return nil
	case <-time.After(5 * time.Minute):
		return errors.New("the master never sent a configuration")
	}
	defer func() {
		if r := a.runnerRef(); r != nil {
			r.Close()
		}
	}()

	for {
		select {
		case prep := <-a.prepCh:
			if err := a.runOne(prep); err != nil {
				a.sendNow(&Msg{Kind: KindFailed, Seq: prep.Seq, Error: err.Error()})
				return err
			}
		case err := <-a.rxErr:
			return err
		case <-a.quit:
			a.logf("master finished; shutting down")
			return nil
		}
	}
}

// applySetup turns the master's configuration into a runnable one for this
// node and prepares the workers.
func (a *Agent) applySetup(s *Setup) error {
	var p config.Portable
	if err := json.Unmarshal(s.Config, &p); err != nil {
		return fmt.Errorf("decoding the master's configuration: %w", err)
	}
	cfg, err := config.FromPortable(p)
	if err != nil {
		return err
	}
	if s.Workers < 1 {
		return fmt.Errorf("master assigned %d workers to this node", s.Workers)
	}
	cfg.Mode = config.ModeThroughput
	cfg.MinThreads, cfg.MaxThreads, cfg.Threads = s.Workers, s.Workers, s.Workers

	dir := s.WorkDir
	if dir == "" {
		dir = a.WorkDir
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("work directory %s: %w", dir, err)
		}
		if dir, err = filepath.Abs(dir); err != nil {
			return fmt.Errorf("work directory: %w", err)
		}
	}
	// Every path is resolved against the work directory here rather than by
	// chdir: the process-wide current directory is not this package's to
	// change, and absolute paths are what the results should record anyway.
	if len(s.Files) == s.Workers {
		cfg.Files = make([]string, len(s.Files))
		for i, f := range s.Files {
			cfg.Files[i] = resolve(dir, f)
		}
		cfg.File = cfg.Files[0]
	} else {
		// Keep the name the user chose with -f, but put it in this node's
		// work directory: the master's path may not exist here.
		base := filepath.Base(cfg.File)
		if base == "" || base == "." || base == string(filepath.Separator) {
			base = "achilles.tmp"
		}
		cfg.Files = nil
		cfg.File = resolve(dir, base)
	}
	if err := writable(cfg.File); err != nil {
		return err
	}
	a.workDir = dir
	a.cfg = cfg
	runner, err := bench.NewClusterRunner(cfg, (*agentCoord)(a), int(s.SeedBase), func(w string) {
		a.logf("warning: %s", w)
	})
	if err != nil {
		return fmt.Errorf("preparing workers: %w", err)
	}
	a.wallMu.Lock()
	a.runner = runner
	a.wallMu.Unlock()
	a.logf("ready: %d worker(s) in %s", s.Workers, filepath.Dir(cfg.File))
	// Acknowledge the setup so the master learns about a node that cannot
	// run before it starts the first test on the others. The node's own
	// facts ride along, so the report can describe the cluster before the
	// first test rather than after the last one.
	return a.conn.Send(&Msg{Kind: KindReady, Seq: setupSeq, Node: a.nodeInfo()})
}

// writable fails early, with a clear message, rather than at the first write
// in the middle of a cluster-wide test.
func writable(path string) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".achilles-probe-*")
	if err != nil {
		return fmt.Errorf("cannot write in %s: %w", dir, err)
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return nil
}

// resolve makes a path from the master absolute in this node's work
// directory. An absolute path from the cluster file is used as written.
func resolve(dir, path string) string {
	if dir == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// runOne runs a single test and reports its results.
func (a *Agent) runOne(prep *Msg) error {
	if prep.Test == nil {
		return fmt.Errorf("test %d arrived with no parameters", prep.Seq)
	}
	t := prep.Test
	tt, err := a.runner.RunTest(prep.Seq, t.Metric, t.Workers, t.FileSize, t.RecordSize)
	if err != nil {
		return err
	}
	msg := &Msg{Kind: KindResult, Seq: prep.Seq, Workers: tt.WorkerDetail}
	if lat := a.runner.LastLatency(); lat != nil {
		msg.Latency = lat.Encode()
	}
	msg.Node = a.nodeInfo()
	return a.sendNow(msg)
}

// nodeInfo describes this node for the master's node table. It is cheap
// enough to gather once per test and keeps the master free of assumptions
// about what a remote node looks like.
func (a *Agent) nodeInfo() *NodeInfo {
	host, _ := os.Hostname()
	info := &NodeInfo{
		Host: host, Platform: runtime.GOOS + "-" + runtime.GOARCH,
		Version: a.Version, WorkDir: a.workDir, CPUs: runtime.NumCPU(),
	}
	if a.cfg != nil {
		h, t := sysinfo.Collect(a.cfg.File)
		info.FSType = t.FSType
		if d := t.Device; d != nil {
			info.Device = d.Name
			if d.Model != "" {
				info.Device += " " + d.Model
			}
		}
		info.MemBytes = h.MemTotal
		if h.LogicalCPUs > 0 {
			info.CPUs = h.LogicalCPUs
		}
		if h.Hostname != "" {
			info.Host = h.Hostname
		}
	}
	return info
}

// readLoop dispatches the master's messages.
func (a *Agent) readLoop() {
	for {
		msg, err := a.conn.Recv(0)
		if err != nil {
			select {
			case a.rxErr <- fmt.Errorf("master connection lost: %w", err):
			default:
			}
			a.closeQuit()
			return
		}
		switch msg.Kind {
		case KindPing:
			select {
			case a.txCh <- &Msg{Kind: KindPong, MasterNs: msg.MasterNs, AgentNs: time.Now().UnixNano()}:
			default:
			}
		case KindSetup:
			if msg.Setup != nil {
				select {
				case a.setupCh <- msg.Setup:
				default:
				}
			}
		case KindPrepare:
			select {
			case a.prepCh <- msg:
			default:
			}
		case KindGo:
			select {
			case a.goCh <- msg.Seq:
			default:
			}
		case KindStonewall:
			a.wallMu.Lock()
			if a.wall != nil && a.wallAt == msg.Seq {
				a.wall.Store(true)
			}
			a.wallMu.Unlock()
		case KindTerminate:
			// Abandon any test in flight rather than finishing it: the
			// master is not waiting for the result any more, and workers
			// that keep running hold the node's test files open.
			if r := a.runnerRef(); r != nil {
				r.Stop()
			}
			a.closeQuit()
			return
		}
	}
}

// writeLoop serialises outbound messages so a benchmark worker never blocks
// on the network.
func (a *Agent) writeLoop() {
	for {
		select {
		case msg := <-a.txCh:
			if err := a.conn.Send(msg); err != nil {
				select {
				case a.rxErr <- fmt.Errorf("sending to master: %w", err):
				default:
				}
				return
			}
		case <-a.quit:
			return
		}
	}
}

// sendNow writes a message on the calling goroutine. Used for results and
// errors, where delivery matters more than never blocking.
func (a *Agent) sendNow(msg *Msg) error { return a.conn.Send(msg) }

// runnerRef reads the runner under the same lock that publishes it, so the
// read loop cannot see a half-built one.
func (a *Agent) runnerRef() *bench.ClusterRunner {
	a.wallMu.Lock()
	defer a.wallMu.Unlock()
	return a.runner
}

func (a *Agent) closeQuit() {
	a.closeOnce.Do(func() { close(a.quit) })
}

func (a *Agent) close() {
	a.closeQuit()
	if a.conn != nil {
		a.conn.Close()
	}
}

// agentCoord is the Agent seen through the benchmark engine's Coordinator
// interface. It is a distinct type so the engine cannot reach anything else.
type agentCoord Agent

// Barrier reports this node ready and waits for the master's release.
func (c *agentCoord) Barrier(seq int) error {
	a := (*Agent)(c)
	if err := a.conn.Send(&Msg{Kind: KindReady, Seq: seq}); err != nil {
		return fmt.Errorf("reporting ready: %w", err)
	}
	for {
		select {
		case got := <-a.goCh:
			if got == seq {
				return nil
			}
		case err := <-a.rxErr:
			return err
		case <-a.quit:
			return errors.New("master went away while waiting at the barrier")
		}
	}
}

// Stonewall registers the flag the master can set from another node.
func (c *agentCoord) Stonewall(seq int, wall *atomic.Bool) func() {
	a := (*Agent)(c)
	a.wallMu.Lock()
	a.wall, a.wallAt = wall, seq
	a.wallMu.Unlock()
	return func() {
		a.wallMu.Lock()
		if a.wallAt == seq {
			a.wall = nil
		}
		a.wallMu.Unlock()
	}
}

// LocalDone tells the master a worker here finished, so it can stonewall the
// rest of the cluster. It never blocks: it is called from a benchmark worker.
func (c *agentCoord) LocalDone(seq int) {
	a := (*Agent)(c)
	select {
	case a.txCh <- &Msg{Kind: KindDone, Seq: seq}:
	default:
	}
}
