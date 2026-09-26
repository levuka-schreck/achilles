// Package cluster runs a benchmark across several machines: one master
// coordinates, and an agent on each node does the I/O.
//
// This replaces iozone's cluster mode (-+m). The shape of the test is the
// same -- one worker process per line of the cluster file, released together
// from a barrier, with a stonewall when the first one finishes -- but the
// plumbing is different in three ways that matter in practice:
//
//   - Agents dial the master, so only the master needs an inbound port.
//     iozone opened listeners on both sides across four port ranges, which
//     firewalls and NAT usually broke.
//   - Messages are newline-delimited JSON, so mixed-architecture and
//     mixed-OS clusters need no byte-order or struct-layout agreement.
//     (iozone hand-rolled an ASCII "neutral format" for the same reason.)
//   - Clock offset between nodes is measured over the control connection
//     during the join, instead of needing iozone's separate PIT time server.
package cluster

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"achilles/internal/hist"
	"achilles/internal/result"
)

// setupSeq is the sequence number an agent uses to acknowledge its setup.
// Tests are numbered from 1, so it can never collide with one.
const setupSeq = 0

// Proto is the wire protocol version. Master and agent must match exactly;
// the payload is JSON, but the meaning of the fields is not negotiated.
const Proto = 1

// DefaultPort is the master's control port. iozone used 20000 and a further
// three ranges above it; achilles needs this one port only.
const DefaultPort = 20000

// Message kinds. Master to agent:
const (
	KindHello     = "hello"     // join accepted, here is your worker id
	KindSetup     = "setup"     // the whole benchmark configuration
	KindPing      = "ping"      // clock offset probe
	KindPrepare   = "prepare"   // parameters for the next test
	KindGo        = "go"        // release the barrier
	KindStonewall = "stonewall" // someone finished: freeze measurement
	KindTerminate = "terminate" // shut down
)

// Agent to master:
const (
	KindJoin   = "join"   // I am here, this is who I am
	KindPong   = "pong"   // clock offset reply
	KindReady  = "ready"  // set up and waiting at the barrier
	KindDone   = "done"   // my workers finished their share
	KindResult = "result" // per-worker results for this test
	KindFailed = "failed" // this node could not run the test
)

// Msg is one protocol message. Only the fields a kind needs are populated,
// so unknown fields from a newer peer are ignored rather than fatal.
type Msg struct {
	Kind string `json:"kind"`
	Seq  int    `json:"seq,omitempty"` // test sequence number

	// join
	Proto     int    `json:"proto,omitempty"`
	Version   string `json:"version,omitempty"`  // achilles version
	Host      string `json:"host,omitempty"`     // as the node sees itself
	Platform  string `json:"platform,omitempty"` // os-arch
	Token     string `json:"token,omitempty"`    // per-run secret issued by the master
	NodeIndex int    `json:"node_index"`         // which cluster-file node this agent is

	// hello
	WorkerID   int `json:"worker_id,omitempty"`
	NumWorkers int `json:"num_workers,omitempty"` // cluster-wide worker count

	// setup
	Setup *Setup `json:"setup,omitempty"`

	// ping/pong
	MasterNs int64 `json:"master_ns,omitempty"`
	AgentNs  int64 `json:"agent_ns,omitempty"`

	// prepare
	Test *TestSpec `json:"test,omitempty"`

	// result
	Workers []result.Worker `json:"workers,omitempty"`
	Latency *hist.Wire      `json:"latency,omitempty"`

	// failed
	Error string `json:"error,omitempty"`

	// node facts, sent with the first result
	Node *NodeInfo `json:"node,omitempty"`
}

// TestSpec is one test the master asks every agent to run. It carries only
// what varies per test; the rest of the configuration is sent once at join
// time as part of Setup.
type TestSpec struct {
	Metric     string `json:"metric"`
	FileSize   int64  `json:"file_size"`
	RecordSize int64  `json:"record_size"`
	Workers    int    `json:"workers"` // workers on THIS node
}

// NodeInfo is what a node reports about itself. It is result.Node so the
// same structure reaches the report without a second translation.
type NodeInfo = result.Node

// Setup is the whole benchmark configuration, sent to each agent once when
// it joins. It is the marshalled config.Config plus the file this node
// should use; agents apply it verbatim so every node runs the same test.
type Setup struct {
	Config   json.RawMessage `json:"config"`
	Files    []string        `json:"files,omitempty"` // explicit per-worker files, when the cluster file gave them
	WorkDir  string          `json:"workdir"`         // run the test here
	Workers  int             `json:"workers"`         // workers this node runs
	SeedBase uint64          `json:"seed_base"`       // this node's first cluster-wide worker id
}

// conn is a framed message connection. Writes are serialised; reads are not,
// so exactly one goroutine may call Recv.
type conn struct {
	c  net.Conn
	r  *bufio.Reader
	mu sync.Mutex
	// closed guards against writing to a torn-down connection.
	closed bool
}

func newConn(c net.Conn) *conn {
	return &conn{c: c, r: bufio.NewReaderSize(c, 64<<10)}
}

// Send writes one message. It is safe to call from several goroutines.
func (k *conn) Send(m *Msg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) > maxMessage {
		return fmt.Errorf("message of %d bytes exceeds the %d byte limit", len(b), maxMessage)
	}
	b = append(b, '\n')
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return net.ErrClosed
	}
	_ = k.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = k.c.Write(b)
	return err
}

// maxMessage bounds a single frame. Results for a few thousand workers fit
// comfortably; anything larger is a bug or a hostile peer.
const (
	maxMessage   = 8 << 20
	writeTimeout = 30 * time.Second
)

// Recv reads one message. deadline of 0 means no timeout.
func (k *conn) Recv(timeout time.Duration) (*Msg, error) {
	if timeout > 0 {
		_ = k.c.SetReadDeadline(time.Now().Add(timeout))
	} else {
		_ = k.c.SetReadDeadline(time.Time{})
	}
	line, err := k.r.ReadString('\n')
	if err != nil {
		if err == io.EOF && line == "" {
			return nil, io.EOF
		}
		return nil, err
	}
	if len(line) > maxMessage {
		return nil, fmt.Errorf("oversized message (%d bytes)", len(line))
	}
	m := new(Msg)
	if err := json.Unmarshal([]byte(line), m); err != nil {
		return nil, fmt.Errorf("malformed message: %w", err)
	}
	return m, nil
}

func (k *conn) Close() error {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
	return k.c.Close()
}

func (k *conn) RemoteAddr() string {
	if k.c == nil {
		return ""
	}
	return k.c.RemoteAddr().String()
}

// dialConn opens a framed connection to a master. It is what an Agent uses
// and what tests use to speak the protocol directly.
func dialConn(addr string) (*conn, error) {
	c, err := net.DialTimeout("tcp", addr, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return newConn(c), nil
}
