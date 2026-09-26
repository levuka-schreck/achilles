// Package bench is the measurement engine: the single-stream tests that
// make up a benchmark surface, throughput mode with its stonewall semantics,
// and the orchestration that turns passes into results.
package bench

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"

	"achilles/internal/clock"
	"achilles/internal/hist"
	"achilles/internal/sysio"
)

// ErrInterrupted is returned when the run was cancelled mid-test.
var ErrInterrupted = errors.New("interrupted")

// Pass is one timed pass of one metric (a "write" pass, a "reread" pass).
type Pass struct {
	Metric    string
	Bytes     int64
	Ops       int64
	ElapsedNs int64
	CPUUserNs int64
	CPUSysNs  int64
	Lat       *hist.Histogram
	VerifyErr error
	Emulated  bool
}

// meter times one pass. The caller's goroutine must be locked to its OS
// thread so per-thread CPU accounting refers to the thread doing the I/O.
type meter struct {
	lat      *hist.Histogram
	trace    *trace
	start    int64
	c0       int64
	u0, s0   int64
	excluded int64 // compute delay (-J) and verification time
}

func newMeter(latency bool, tr *trace) *meter {
	m := &meter{trace: tr}
	if latency || tr != nil {
		m.lat = hist.New()
	}
	return m
}

func (m *meter) begin() {
	m.c0, m.u0, m.s0 = sysio.ThreadCPU()
	m.start = clock.Now()
}

// opStart returns a timestamp only when per-op timing is enabled, so the
// no-latency mode pays nothing per operation.
func (m *meter) opStart() int64 {
	if m.lat == nil {
		return 0
	}
	return clock.Now()
}

// opEnd is kept tiny so it inlines to a nil check in no-latency mode.
func (m *meter) opEnd(t0, off int64, n int) {
	if m.lat != nil {
		m.record(t0, off, n)
	}
}

func (m *meter) record(t0, off int64, n int) {
	d := clock.Now() - t0
	m.lat.Record(d)
	if m.trace != nil {
		m.trace.add(off, d, n)
	}
}

// exclude runs f and removes its duration from the timed region.
func (m *meter) exclude(f func()) {
	t := clock.Now()
	f()
	m.excluded += clock.Now() - t
}

func (m *meter) end(p *Pass) {
	now := clock.Now()
	p.ElapsedNs = now - m.start - m.excluded
	if p.ElapsedNs < 1 {
		p.ElapsedNs = 1
	}
	c1, u1, s1 := sysio.ThreadCPU()
	p.CPUUserNs, p.CPUSysNs = splitCPU(c1-m.c0, u1-m.u0, s1-m.s0)
	p.Lat = m.lat
	if m.trace != nil {
		m.trace.flush()
	}
}

// splitCPU apportions a precise CPU total using the tick-sampled
// user/system deltas. When no tick landed in the interval the split is
// unknown and everything is reported as system time (the dominant share
// for I/O loops), keeping the total exact.
func splitCPU(total, du, ds int64) (user, sys int64) {
	if total <= 0 {
		return 0, 0
	}
	if du+ds <= 0 {
		return 0, total
	}
	user = total * du / (du + ds)
	return user, total - user
}

// trace records per-operation offset and latency (iozone -Q, --trace).
type trace struct {
	path    string
	classic bool
	offs    []int64
	lats    []int64
	sizes   []int32
}

func newTrace(dir, name string, classic bool, capacity int64) *trace {
	if capacity > 1<<24 {
		capacity = 1 << 24
	}
	return &trace{path: filepath.Join(dir, name), classic: classic,
		offs: make([]int64, 0, capacity), lats: make([]int64, 0, capacity), sizes: make([]int32, 0, capacity)}
}

func (t *trace) add(off, lat int64, n int) {
	t.offs = append(t.offs, off)
	t.lats = append(t.lats, lat)
	t.sizes = append(t.sizes, int32(n))
}

func (t *trace) flush() {
	f, err := os.Create(t.path)
	if err != nil {
		return
	}
	defer f.Close()
	w := bufio.NewWriterSize(f, 1<<20)
	defer w.Flush()
	if t.classic {
		fmt.Fprintf(w, "Offset in Kbytes   Latency in microseconds  Transfer size in bytes\n")
		for i := range t.offs {
			fmt.Fprintf(w, "%-8d %8.2f %8d\n", t.offs[i]/1024, float64(t.lats[i])/1e3, t.sizes[i])
		}
		return
	}
	fmt.Fprintf(w, "offset_bytes,latency_ns,size_bytes\n")
	for i := range t.offs {
		fmt.Fprintf(w, "%d,%d,%d\n", t.offs[i], t.lats[i], t.sizes[i])
	}
}

// stopFlag is checked once per operation; an atomic load costs ~1 ns.
type stopFlag = atomic.Bool

var cpuSink atomic.Uint64

// purger emulates iozone -p: touch a cache-sized buffer between operations.
type purger struct {
	buf  []byte
	line int
}

func newPurger(size, line int64) (*purger, error) {
	b, err := sysio.Alloc(int(2 * size))
	if err != nil {
		return nil, err
	}
	if line < 8 {
		line = 8
	}
	for i := range b {
		b[i] = byte(i)
	}
	return &purger{buf: b, line: int(line)}, nil
}

func (p *purger) touch(n int64) {
	if n > int64(len(p.buf)/2) {
		n = int64(len(p.buf) / 2)
	}
	var x byte
	for i := 0; i < int(n); i += p.line {
		x += p.buf[i]
	}
	cpuSink.Add(uint64(x))
}

func (p *purger) close() { sysio.Free(p.buf) }

func fileExists(path string) bool {
	_, ok := sysio.FileSize(path)
	return ok
}
