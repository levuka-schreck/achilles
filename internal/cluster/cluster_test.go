package cluster

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"achilles/internal/config"
	"achilles/internal/hist"
)

func TestParseHostsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hosts")
	body := `# a comment
  # an indented comment

node1  /mnt/test  /usr/local/bin/achilles
node1  /mnt/test  /usr/local/bin/achilles      # a second worker on node1
user@node2  /mnt/test  /opt/achilles  /mnt/test/explicit.dat
node3	/mnt/test	/opt/achilles
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ParseHostsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(got), got)
	}
	if got[0].Host != "node1" || got[0].WorkDir != "/mnt/test" || got[0].Exec != "/usr/local/bin/achilles" {
		t.Errorf("entry 0: %+v", got[0])
	}
	if got[2].Host != "user@node2" || got[2].File != "/mnt/test/explicit.dat" {
		t.Errorf("entry 2 should keep user@host and the explicit file: %+v", got[2])
	}
	if got[3].Host != "node3" || got[3].Exec != "/opt/achilles" {
		t.Errorf("tab-separated entry: %+v", got[3])
	}
	// Listing a host twice must produce two workers but one agent.
	groups := GroupByHost(got)
	if len(groups) != 3 || len(groups[0]) != 2 {
		t.Errorf("grouping: %d groups, first has %d", len(groups), len(groups[0]))
	}
	if names := Names(got); len(names) != 3 || names[0] != "node1" {
		t.Errorf("names: %v", names)
	}
}

func TestParseHostsFileRejectsBadLines(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{
		"node1 /mnt\n",                   // too few fields
		"node1 /mnt /bin/achilles a b\n", // too many
		"# only comments\n\n",            // nothing usable
	} {
		path := filepath.Join(dir, "h")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ParseHostsFile(path); err == nil {
			t.Errorf("%q was accepted", body)
		}
	}
	if _, err := ParseHostsFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing cluster file was accepted")
	}
}

// A message must survive the trip in both directions unchanged: the whole
// point of JSON framing is that a mixed-architecture cluster agrees.
func TestMessageRoundTrip(t *testing.T) {
	in := &Msg{
		Kind: KindPrepare, Seq: 7, Proto: Proto, Version: "1.2.3",
		Host: "node4", Platform: "windows-arm64", Token: "abc", NodeIndex: 2,
		Test: &TestSpec{Metric: "randread", FileSize: 1 << 30, RecordSize: 64 << 10, Workers: 3},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Msg
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Kind != in.Kind || out.Seq != in.Seq || out.NodeIndex != in.NodeIndex || out.Token != in.Token {
		t.Errorf("header: %+v", out)
	}
	if out.Test == nil || *out.Test != *in.Test {
		t.Errorf("test spec: %+v", out.Test)
	}
	// NodeIndex 0 is a real node, so it must not be dropped by omitempty.
	b, _ = json.Marshal(&Msg{Kind: KindJoin, NodeIndex: 0})
	if !strings.Contains(string(b), "node_index") {
		t.Errorf("node_index 0 was dropped from the wire: %s", b)
	}
}

// Latency histograms must merge from raw buckets. Summarising twice would
// give a quantile of quantiles, which is not a quantile.
func TestLatencyMergesExactly(t *testing.T) {
	a, b := hist.New(), hist.New()
	for i := 1; i <= 1000; i++ {
		a.Record(int64(i) * 1000)
		b.Record(int64(i) * 2000)
	}
	wire := b.Encode()
	blob, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var back hist.Wire
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}
	decoded, err := back.Decode()
	if err != nil {
		t.Fatal(err)
	}
	direct := hist.New()
	direct.Merge(a)
	direct.Merge(b)
	overWire := hist.New()
	overWire.Merge(a)
	overWire.Merge(decoded)
	if direct.Count() != overWire.Count() {
		t.Fatalf("count: direct %d, over the wire %d", direct.Count(), overWire.Count())
	}
	for _, q := range []float64{0.5, 0.9, 0.99, 1} {
		if d, w := direct.Quantile(q), overWire.Quantile(q); d != w {
			t.Errorf("p%.0f: direct %.0f, over the wire %.0f", q*100, d, w)
		}
	}
}

func TestLatencyDecodeRejectsCorruption(t *testing.T) {
	h := hist.New()
	h.Record(5000)
	w := h.Encode()
	w.Count = 99 // claims more than the buckets hold
	if _, err := w.Decode(); err == nil {
		t.Error("a histogram whose counts disagree with its total was accepted")
	}
	w = h.Encode()
	w.Buckets[1<<20] = 1 // a bucket index this build does not have
	if _, err := w.Decode(); err == nil {
		t.Error("an out-of-range bucket index was accepted")
	}
}

func TestShellQuote(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"/usr/local/bin/achilles", "/usr/local/bin/achilles"},
		{"C:\\achilles\\achilles.exe", "C:\\achilles\\achilles.exe"},
		{"", "''"},
		{"/path with spaces/achilles", "'/path with spaces/achilles'"},
		{"a'b", `'a'\''b'`},
		{"; rm -rf /", "'; rm -rf /'"},
		{"$(whoami)", "'$(whoami)'"},
	} {
		if got := shellQuote(c.in); got != c.want {
			t.Errorf("shellQuote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestIsLoopback(t *testing.T) {
	for _, c := range []struct {
		host string
		want bool
	}{
		{"localhost", true}, {"LOCALHOST", true}, {"localhost.localdomain", true},
		{"127.0.0.1", true}, {"127.1.2.3", true}, {"::1", true},
		{"node1", false}, {"10.0.0.4", false}, {"head.example.com", false},
	} {
		if got := isLoopback(c.host); got != c.want {
			t.Errorf("isLoopback(%q) = %v", c.host, got)
		}
	}
	if hostOnly("user@node2") != "node2" {
		t.Error("hostOnly should strip the ssh user")
	}
}

func TestShortDur(t *testing.T) {
	for _, c := range []struct {
		ns   int64
		want string
	}{
		{412, "412ns"}, {25_000, "25us"}, {2_500_000, "2.50ms"}, {3_000_000_000, "3.00s"},
	} {
		if got := shortDur(c.ns); got != c.want {
			t.Errorf("shortDur(%d) = %q, want %q", c.ns, got, c.want)
		}
	}
	if got := signedDur(-25_000); got != "-25us" {
		t.Errorf("signedDur(-25000) = %q", got)
	}
}

// A full run over loopback: a master and two agents, a real barrier, a real
// stonewall and real file I/O. This is the test that would catch a protocol
// or coordination regression.
func TestClusterRunEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("does real file I/O")
	}
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Mode = config.ModeThroughput
	cfg.FileSizes = []int64{256 << 10}
	cfg.RecordSizes = []int64{64 << 10}
	cfg.Groups = []config.Group{0}
	cfg.MinThreads, cfg.MaxThreads, cfg.Threads = 3, 3, 3
	cfg.PatternName = "random"
	cfg.Verify = true
	cfg.Stonewall = false // every worker must finish, so totals are exact
	cfg.KeepFiles = false

	entries := []Entry{
		{Host: "a", WorkDir: filepath.Join(dir, "a"), Exec: "unused"},
		{Host: "a", WorkDir: filepath.Join(dir, "a"), Exec: "unused"},
		{Host: "b", WorkDir: filepath.Join(dir, "b"), Exec: "unused"},
	}
	m := &Master{
		Cfg: cfg, Entries: entries, Bind: "127.0.0.1", portIsAuto: true,
		Host: "127.0.0.1", NoLaunch: true, Timeout: 30 * time.Second,
	}
	// Port 0 asks the OS for a free port, so parallel tests cannot collide.
	if err := m.listen(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	agentErr := make(chan error, 2)
	for i := 0; i < 2; i++ {
		a := &Agent{
			Master: m.Addr(), Token: m.Token(), NodeIndex: i,
			Version: "test", WorkDir: entries[i*2].WorkDir,
		}
		go func() { agentErr <- a.Run() }()
	}
	if err := m.Accept(); err != nil {
		t.Fatalf("bringing the cluster up: %v", err)
	}
	if got := m.Workers(); got != 3 {
		t.Fatalf("Workers() = %d, want 3", got)
	}

	for _, metric := range []string{"write", "read"} {
		tt, err := m.RunTest(metric, 3, cfg.FileSizes[0], cfg.RecordSizes[0])
		if err != nil {
			t.Fatalf("%s: %v", metric, err)
		}
		if tt.Workers != 3 || len(tt.WorkerDetail) != 3 {
			t.Fatalf("%s: %d workers, %d details", metric, tt.Workers, len(tt.WorkerDetail))
		}
		var counted int64
		seen := map[int]bool{}
		nodes := map[string]int{}
		for _, w := range tt.WorkerDetail {
			if seen[w.ID] {
				t.Errorf("%s: worker id %d appears twice", metric, w.ID)
			}
			seen[w.ID] = true
			nodes[w.Node]++
			counted += w.Bytes
			if w.Node == "" {
				t.Errorf("%s: worker %d has no node", metric, w.ID)
			}
		}
		if want := 3 * cfg.FileSizes[0]; counted != want {
			t.Errorf("%s: counted %d bytes, want %d", metric, counted, want)
		}
		if nodes["a"] != 2 || nodes["b"] != 1 {
			t.Errorf("%s: workers per node %v, want a=2 b=1", metric, nodes)
		}
		if tt.ChildrenBps <= 0 || tt.AvgBps <= 0 {
			t.Errorf("%s: children %.0f avg %.0f", metric, tt.ChildrenBps, tt.AvgBps)
		}
	}

	// Running with fewer workers than the cluster file lists must use the
	// first lines of the file, which is how -l/-u ramps across a cluster.
	tt, err := m.RunTest("write", 2, cfg.FileSizes[0], cfg.RecordSizes[0])
	if err != nil {
		t.Fatalf("2-worker test: %v", err)
	}
	if len(tt.WorkerDetail) != 2 || tt.WorkerDetail[0].Node != "a" || tt.WorkerDetail[1].Node != "a" {
		t.Errorf("a 2-worker test should use node a's two workers: %+v", tt.WorkerDetail)
	}
	if _, err := m.RunTest("write", 99, cfg.FileSizes[0], cfg.RecordSizes[0]); err == nil {
		t.Error("asking for more workers than the cluster file lists should fail")
	}

	nodes := m.Nodes()
	if len(nodes) != 2 {
		t.Fatalf("Nodes() returned %d", len(nodes))
	}
	for _, n := range nodes {
		if n.Platform == "" || n.WorkDir == "" || n.CPUs == 0 {
			t.Errorf("node %s is missing self-reported facts: %+v", n.Name, n)
		}
	}

	m.Close()
	for i := 0; i < 2; i++ {
		select {
		case err := <-agentErr:
			if err != nil {
				t.Errorf("agent exited with %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("an agent did not exit after the master closed")
		}
	}
}

// An agent speaking a different protocol version must be refused with a
// message that says what to do, not allowed to corrupt a run.
func TestJoinRejectsWrongProtocolAndToken(t *testing.T) {
	cfg := config.Defaults()
	cfg.Mode = config.ModeThroughput
	cfg.FileSizes, cfg.RecordSizes = []int64{1 << 20}, []int64{64 << 10}
	m := &Master{
		Cfg: cfg, Entries: []Entry{{Host: "a", WorkDir: t.TempDir(), Exec: "x"}},
		Bind: "127.0.0.1", portIsAuto: true, Host: "127.0.0.1", NoLaunch: true,
		Timeout: 3 * time.Second,
	}
	if err := m.listen(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	// Accept runs until its timeout: nothing valid ever joins, which is the
	// point. Each bad join must still get a reply saying why.
	accepted := make(chan error, 1)
	go func() { accepted <- m.Accept() }()

	for _, c := range []struct {
		name string
		msg  *Msg
		want string
	}{
		{"wrong proto", &Msg{Kind: KindJoin, Proto: Proto + 99, Token: m.Token(), Host: "a"}, "protocol"},
		{"wrong token", &Msg{Kind: KindJoin, Proto: Proto, Token: "nope", Host: "a"}, "token"},
		{"not a join", &Msg{Kind: KindReady, Proto: Proto, Token: m.Token()}, "join"},
		{"bad index", &Msg{Kind: KindJoin, Proto: Proto, Token: m.Token(), NodeIndex: 5}, "index"},
	} {
		k, err := dialConn(m.Addr())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := k.Send(c.msg); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		reply, err := k.Recv(10 * time.Second)
		if err != nil {
			t.Fatalf("%s: no reply: %v", c.name, err)
		}
		if reply.Kind != KindTerminate || !strings.Contains(reply.Error, c.want) {
			t.Errorf("%s: got kind %q error %q, want a terminate mentioning %q",
				c.name, reply.Kind, reply.Error, c.want)
		}
		k.Close()
	}
	select {
	case err := <-accepted:
		if err == nil {
			t.Error("Accept should have timed out with nothing valid joined")
		}
	case <-time.After(20 * time.Second):
		t.Error("Accept did not return after its timeout")
	}
}
