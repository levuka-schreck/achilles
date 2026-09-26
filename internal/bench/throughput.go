package bench

import (
	"fmt"
	"io"
	"math"
	"runtime"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"achilles/internal/clock"
	"achilles/internal/config"
	"achilles/internal/datagen"
	"achilles/internal/hist"
	"achilles/internal/result"
	"achilles/internal/sysio"
)

type opKind int

const (
	kSeqWrite opKind = iota
	kSeqRead
	kBackRead
	kStrideRead
	kRandRead
	kRandWrite
)

func (k opKind) writes() bool { return k == kSeqWrite || k == kRandWrite }

// tpRunner runs iozone's throughput mode: N workers, one file each,
// released together from a barrier.
type tpRunner struct {
	cfg   *config.Config
	stop  *stopFlag
	warn  func(string)
	files []string
	gens  []*datagen.Generator
	// coord is set only in cluster mode: it holds the barrier until every
	// node is ready and carries the stonewall across machines.
	coord Coordinator
	seq   int
	// lastLat is the merged latency histogram of the most recent test,
	// kept raw so a cluster agent can ship buckets rather than quantiles.
	lastLat *hist.Histogram
}

func newTP(cfg *config.Config, stop *stopFlag, warn func(string)) (*tpRunner, error) {
	return newTPStream(cfg, stop, warn, 0)
}

// newTPStream is newTP with a data-stream offset. In cluster mode each node
// starts its streams past the nodes before it, so no two workers anywhere in
// the cluster write the same bytes: identical data across nodes would let a
// deduplicating array serve the whole cluster from one copy.
func newTPStream(cfg *config.Config, stop *stopFlag, warn func(string), streamBase int) (*tpRunner, error) {
	n := cfg.MaxThreads
	t := &tpRunner{cfg: cfg, stop: stop, warn: warn}
	for i := 0; i < n; i++ {
		if i < len(cfg.Files) {
			t.files = append(t.files, cfg.Files[i])
		} else {
			t.files = append(t.files, defaultWorkerFile(cfg.File, i))
		}
	}
	// A sweep runs several record sizes through the same generators, so the
	// pool must be sized for the largest of them, not the first.
	rec := cfg.RecordSizes[0]
	for _, r := range cfg.RecordSizes {
		if r > rec {
			rec = r
		}
	}
	for i := 0; i < n; i++ {
		g, err := datagen.NewWithPeriod(cfg.Pattern, rec, rec, cfg.Pool, cfg.DataSeed, streamBase+i+1)
		if err != nil {
			t.close()
			return nil, err
		}
		g.SetMinCellPeriod(cfg.Pool)
		g.Use(rec, rec)
		t.gens = append(t.gens, g)
	}
	return t, nil
}

func (t *tpRunner) close() {
	for _, g := range t.gens {
		g.Close()
	}
	if !t.cfg.KeepFiles {
		for _, f := range t.files {
			sysio.Remove(f)
		}
	}
}

// plan maps a throughput-mode metric to the operation each worker runs.
func (t *tpRunner) plan(metric string, id, n int) (opKind, string) {
	switch metric {
	case "write", "rewrite", "pwrite":
		return kSeqWrite, ""
	case "read", "reread", "pread":
		return kSeqRead, ""
	case "bkwdread":
		return kBackRead, ""
	case "strideread":
		return kStrideRead, ""
	case "randread":
		return kRandRead, ""
	case "randwrite":
		return kRandWrite, ""
	case "mix":
		// iozone: the first pct*N/100 workers read, the rest write; without
		// -+p, even workers read and odd workers write.
		reader := id%2 == 0
		if t.cfg.MixReadPct > 0 {
			reader = id < t.cfg.MixReadPct*n/100
		}
		switch {
		case reader && t.cfg.SeqMix:
			return kSeqRead, "reader"
		case reader:
			return kRandRead, "reader"
		case t.cfg.SeqMix:
			return kSeqWrite, "writer"
		}
		return kRandWrite, "writer"
	}
	return kSeqRead, ""
}

type workerOut struct {
	w   result.Worker
	lat *hist.Histogram
	err error
}

// runTest runs one metric with n workers.
func (t *tpRunner) runTest(metric string, n int, fs, rec int64) (*result.ThroughputTest, error) {
	c := t.cfg
	numrecs := fs / rec
	// A sweep changes the record size between tests, and the generator's
	// repeat period is derived from it.
	for _, g := range t.gens {
		g.Use(rec, rec)
	}
	creates := metric == "write" || metric == "pwrite"
	if !creates {
		if err := t.ensureFiles(n, numrecs, rec); err != nil {
			return nil, err
		}
	}
	// Each locked worker needs its own scheduler slot, or short page-cache
	// syscalls would serialize in the Go scheduler instead of competing in
	// the kernel the way iozone's threads do.
	if want := n + 2; runtime.GOMAXPROCS(0) < want {
		prev := runtime.GOMAXPROCS(want)
		defer runtime.GOMAXPROCS(prev)
	}
	debug.FreeOSMemory()

	var ready, done sync.WaitGroup
	var wall atomic.Bool
	starts := make([]chan struct{}, n)
	outs := make([]workerOut, n)
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		starts[i] = make(chan struct{})
		kind, role := t.plan(metric, i, n)
		go func(i int, kind opKind, role string) {
			defer done.Done()
			t.worker(i, metric, kind, role, creates, numrecs, rec, &ready, starts[i], &wall, &outs[i])
		}(i, kind, role)
	}
	ready.Wait()
	// In cluster mode every node's workers are set up before any of them
	// start, so the test measures concurrent I/O rather than a staggered
	// ramp. The master releases all nodes at once.
	if t.coord != nil {
		cancel := t.coord.Stonewall(t.seq, &wall)
		defer cancel()
		if err := t.coord.Barrier(t.seq); err != nil {
			t.stop.Store(true)
			for i := range starts {
				close(starts[i])
			}
			done.Wait()
			return nil, err
		}
	}
	for i := range starts {
		close(starts[i])
		if c.StartDelay > 0 && i < n-1 {
			time.Sleep(c.StartDelay)
		}
	}
	p0 := clock.Now()
	done.Wait()
	parent := clock.Now() - p0
	if t.stop.Load() {
		return nil, ErrInterrupted
	}

	tt := &result.ThroughputTest{Metric: metric, Workers: n, FileSize: fs, RecordSize: rec, ParentNs: parent}
	lat := hist.New()
	var counted, cpu int64
	tt.MinBps, tt.MinXferBytes = math.Inf(1), math.MaxInt64
	for i := range outs {
		o := &outs[i]
		if o.err != nil {
			return nil, fmt.Errorf("worker %d (%s): %w", i, t.files[i], o.err)
		}
		w := o.w
		tt.WorkerDetail = append(tt.WorkerDetail, w)
		tt.ChildrenBps += w.Throughput
		tt.MinBps = math.Min(tt.MinBps, w.Throughput)
		tt.MaxBps = math.Max(tt.MaxBps, w.Throughput)
		tt.MinXferBytes = min(tt.MinXferBytes, w.Bytes)
		counted += w.Bytes
		cpu += w.CPUUserNs + w.CPUSysNs
		lat.Merge(o.lat)
	}
	t.lastLat = lat
	tt.AvgBps = tt.ChildrenBps / float64(n)
	tt.ParentBps = float64(counted) / (float64(parent) / 1e9)
	tt.CPUUtil = float64(cpu) / float64(parent)
	if c.Latency && lat.Count() > 0 {
		tt.Latency = lat.Summarize(c.Histograms)
	}
	tt.Warnings = t.diagnose(tt)
	return tt, nil
}

// diagnose explains results that iozone printed without comment.
func (t *tpRunner) diagnose(tt *result.ThroughputTest) []string {
	var w []string
	n := tt.Workers
	if t.cfg.Stonewall && n > 1 {
		var starved []int
		minC, minID := 2.0, -1
		for _, d := range tt.WorkerDetail {
			if d.Completion < 0.5 {
				starved = append(starved, d.ID)
			}
			if d.Completion < minC {
				minC, minID = d.Completion, d.ID
			}
		}
		if len(starved) > 0 {
			sort.Ints(starved)
			w = append(w, fmt.Sprintf("stonewall imbalance: %d of %d workers had done less than half their work when the first one finished (worker %d reached %.0f%%). "+
				"Children-see and per-worker figures describe an unequal race, not steady-state concurrency; "+
				"rerun with -x to disable the stonewall, or use fewer workers than CPUs (%d).",
				len(starved), n, minID, minC*100, runtime.NumCPU()))
		}
	}
	if m, ok := config.MetricByKey(tt.Metric); ok && m.Kind == "write" && tt.ParentBps > 0 {
		if ratio := tt.ChildrenBps / tt.ParentBps; ratio > 3 && !t.cfg.IncludeFsync && !t.cfg.Direct && !t.cfg.OSync {
			w = append(w, fmt.Sprintf("children see %.1fx more than the parent: writes landed in the page cache and the untimed flush afterwards dominated wall time. Add -e to include fsync in the measurement.", ratio))
		}
	}
	return w
}

// ensureFiles writes any worker file that is missing or the wrong size.
func (t *tpRunner) ensureFiles(n int, numrecs, rec int64) error {
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		if sz, ok := sysio.FileSize(t.files[i]); ok && sz == numrecs*rec {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = prepareFile(t.files[i], numrecs*rec, rec, t.gens[i], t.cfg.Direct)
		}(i)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func (t *tpRunner) worker(id int, metric string, kind opKind, role string, creates bool, numrecs, rec int64,
	ready *sync.WaitGroup, start <-chan struct{}, wall *atomic.Bool, out *workerOut) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c := t.cfg
	signaled := false
	signal := func() {
		if !signaled {
			signaled = true
			ready.Done()
		}
	}
	defer signal() // never leave the barrier hanging on a setup error

	if c.PinCPU >= 0 {
		_ = sysio.PinCurrentThread((c.PinCPU + id) % runtime.NumCPU())
	}
	path := t.files[id]
	gen := t.gens[id]
	writes := kind.writes()
	positional := metric == "pwrite" || metric == "pread"
	opts := sysio.OpenOpts{Read: true, Write: writes, Direct: c.Direct, RSync: c.ORSync && !writes}
	if writes {
		opts.Sync, opts.DSync, opts.RSync = c.OSync, c.ODSync, c.ORSync
	}
	if creates {
		if !c.NoTruncate {
			sysio.Remove(path)
		}
		opts.Create, opts.Trunc = true, !c.NoTruncate
	}
	f, err := sysio.Open(path, opts)
	if err != nil {
		out.err = err
		return
	}
	buf, err := sysio.Alloc(int(rec))
	if err != nil {
		f.Close()
		out.err = err
		return
	}
	defer sysio.Free(buf)
	prefault(buf)
	var maddr []byte
	if c.Mmap && !positional {
		if writes {
			if err = f.Truncate(numrecs * rec); err == nil {
				maddr, err = f.Map(numrecs*rec, true)
			}
		} else {
			maddr, err = f.Map(numrecs*rec, false)
		}
		if err != nil {
			f.Close()
			out.err = err
			return
		}
	}
	var perm []uint32
	if kind == kRandRead || kind == kRandWrite {
		perm = permutation(numrecs, c.Seed+uint64(id)+1)
	}
	gen.SetGeneration(uint32(100 + len(metric)))
	f.Fsync()
	var lat *hist.Histogram
	if c.Latency {
		lat = hist.New()
	}
	signal()
	<-start

	c0, u0, s0 := sysio.ThreadCPU()
	t0 := clock.Now()
	var counted, total, ops, excluded, frozen, frozenExcl int64
	var cp, wrap int64
	stopped := false
	var verr error
	for i := int64(0); i < numrecs; i++ {
		if t.stop.Load() {
			break
		}
		if c.Stonewall && !stopped && wall.Load() {
			// Another worker finished: freeze this worker's measurement.
			// Writers keep going so the file is complete for later tests;
			// readers stop (iozone semantics).
			stopped, frozen, frozenExcl = true, clock.Now()-t0, excluded
			if !writes {
				break
			}
		}
		if c.Compute > 0 {
			excluded += clock.Spin(c.Compute)
		}
		var off int64
		switch kind {
		case kSeqWrite, kSeqRead:
			off = i * rec
		case kBackRead:
			off = (numrecs - 1 - i) * rec
		case kStrideRead:
			off = cp
		default:
			off = int64(perm[i]) * rec
		}
		var src []byte
		if writes {
			src = gen.Source(off, int(rec))
		}
		var ts int64
		if lat != nil {
			ts = clock.Now()
		}
		switch {
		case maddr != nil && writes:
			copy(maddr[off:off+rec], src)
			if c.Msync != "" {
				err = sysio.Msync(maddr[off:off+rec], c.Msync == "sync")
			}
		case maddr != nil:
			copy(buf, maddr[off:off+rec])
		case positional && writes:
			_, err = f.Pwrite(src, off)
		case positional:
			_, err = f.Pread(buf, off)
		case kind == kSeqWrite:
			_, err = f.Write(src)
		case kind == kSeqRead:
			_, err = f.Read(buf)
		default:
			if _, err = f.Seek(off, io.SeekStart); err == nil {
				if writes {
					_, err = f.Write(src)
				} else {
					_, err = f.Read(buf)
				}
			}
		}
		if err != nil {
			out.err = err
			break
		}
		total += rec
		// iozone counts an operation only if no worker had finished by the
		// time it completed.
		if !(c.Stonewall && wall.Load()) {
			counted += rec
			ops++
			if lat != nil {
				lat.Record(clock.Now() - ts)
			}
		}
		if kind == kStrideRead {
			cp += rec
			if cp+c.Stride*rec >= numrecs*rec-rec {
				wrap++
				if numrecs <= c.Stride {
					cp = 0
				} else {
					cp = (wrap % numrecs) * rec
				}
			} else {
				cp += c.Stride*rec - rec
			}
		}
		if c.Verify && !writes && verr == nil {
			v0 := clock.Now()
			verr = gen.Verify(buf, off)
			excluded += clock.Now() - v0
		}
	}
	if !stopped && c.Stonewall {
		wall.Store(true)
		if t.coord != nil {
			// First finisher on this node: the master stonewalls the rest
			// of the cluster.
			t.coord.LocalDone(t.seq)
		}
	}
	if c.IncludeFsync && writes {
		if maddr != nil {
			sysio.Msync(maddr, true)
		} else {
			f.Fsync()
		}
	}
	if c.IncludeClose {
		sysio.Unmap(maddr)
		maddr = nil
		f.Close()
	}
	elapsed := clock.Now() - t0 - excluded
	if stopped {
		elapsed = frozen - frozenExcl
	}
	c1, u1, s1 := sysio.ThreadCPU()
	cpuUser, cpuSys := splitCPU(c1-c0, u1-u0, s1-s0)
	// Untimed flush. iozone did this before the child exited, so it counts
	// toward the parent's wall time but not the child's.
	if maddr != nil {
		if writes {
			sysio.Msync(maddr, true)
		}
		sysio.Unmap(maddr)
	} else if writes && !c.IncludeClose {
		f.Fsync()
	}
	f.Close()
	if verr != nil && out.err == nil {
		out.err = verr
	}
	if elapsed < 1 {
		elapsed = 1
	}
	planned := numrecs * rec
	out.w = result.Worker{
		ID: id, File: path, Role: role, Bytes: counted, TotalBytes: total, Ops: ops,
		ElapsedNs: elapsed, Throughput: float64(counted) / (float64(elapsed) / 1e9),
		Completion: float64(counted) / float64(planned), Stonewalled: stopped,
		CPUUserNs: cpuUser, CPUSysNs: cpuSys,
	}
	out.lat = lat
}
