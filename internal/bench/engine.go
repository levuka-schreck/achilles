package bench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"time"

	"achilles/internal/clock"
	"achilles/internal/config"
	"achilles/internal/hist"
	"achilles/internal/result"
	"achilles/internal/sysinfo"
	"achilles/internal/sysio"
	"achilles/internal/units"
)

// Events receives progress so output can stream as cells complete.
type Events interface {
	Begin(r *result.Result)
	Cell(fileSize, recSize int64, cells []*result.Cell)
	Throughput(t *result.ThroughputTest)
	Warn(msg string)
	End(r *result.Result)
}

// Distributed runs throughput tests across a cluster. The command wires
// this to a cluster master; the engine only needs to know that someone else
// is running the workers.
type Distributed interface {
	// Workers is the number of workers the cluster file provides.
	Workers() int
	// RunTest runs one test with the first `workers` of them.
	RunTest(metric string, workers int, fileSize, recSize int64) (*result.ThroughputTest, error)
	// Nodes describes the machines taking part, for the report.
	Nodes() []result.Node
}

// Engine runs a configured benchmark.
type Engine struct {
	Cfg     *config.Config
	Ev      Events
	Tool    result.Tool
	Analyze func(*result.Result) []result.Finding
	// Cluster is set only for a distributed run (-+m). The engine then
	// coordinates instead of doing I/O itself.
	Cluster Distributed
}

// Run executes the benchmark. On error or interruption it still returns
// the partial result so completed cells are never lost.
func (e *Engine) Run(ctx context.Context) (*result.Result, error) {
	c := e.Cfg
	target := c.File
	if c.Mode == config.ModeThroughput && len(c.Files) > 0 {
		target = c.Files[0]
	}
	host, tgt := sysinfo.Collect(target)
	r := &result.Result{
		Schema:  result.Schema,
		Tool:    e.Tool,
		RunID:   newRunID(),
		Label:   c.Label,
		Started: time.Now(),
		Config:  c,
		Pattern: c.Pattern.Describe(),
		Env: result.Env{DirectIO: sysio.DirectMechanism, CPUScope: sysio.ThreadCPUScope,
			VectorIO: sysio.VectorMechanism, Syscalls: sysio.SyscallPath, Timer: clock.Calibrate()},
		Host:       host,
		Target:     tgt,
		Boundaries: host.Boundaries(),
		Metrics:    c.ActiveMetrics(),
	}
	warn := func(msg string) {
		r.Warnings = append(r.Warnings, msg)
		if e.Ev != nil {
			e.Ev.Warn(msg)
		}
	}
	if err := preflight(c, &tgt); err != nil {
		return r, err
	}
	if e.Cluster != nil {
		// Nodes describe themselves when they accept their configuration,
		// which has already happened, so the banner can list the cluster.
		r.Nodes = e.Cluster.Nodes()
	}
	if e.Ev != nil {
		e.Ev.Begin(r)
	}
	for _, w := range c.Warnings {
		warn(w)
	}

	var stop stopFlag
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			stop.Store(true)
		case <-done:
		}
	}()

	var err error
	switch {
	case e.Cluster != nil:
		err = e.runCluster(r, &stop, warn)
		r.Nodes = e.Cluster.Nodes()
	case c.Mode == config.ModeThroughput:
		err = e.runThroughput(r, &stop, warn)
	default:
		err = e.runSingle(r, &stop, warn)
	}
	r.Finished = time.Now()
	if errors.Is(err, ErrInterrupted) {
		r.Interrupted = true
		err = nil
	}
	if e.Analyze != nil {
		r.Findings = e.Analyze(r)
	}
	if e.Ev != nil {
		e.Ev.End(r)
	}
	return r, err
}

// preflight catches configurations that would fail midway or mislead.
func preflight(c *config.Config, t *sysinfo.Target) error {
	if c.Direct && t.Device != nil && t.Device.LogicalBlockSize > 0 {
		lbs := t.Device.LogicalBlockSize
		for _, r := range c.RecordSizes {
			if r%lbs != 0 {
				return fmt.Errorf("-I (O_DIRECT) needs record sizes that are multiples of the device's %d-byte logical block size; %d is not", lbs, r)
			}
		}
	}
	need := int64(0)
	switch c.Mode {
	case config.ModeThroughput:
		need = c.FileSizes[0] * int64(c.MaxThreads)
		if c.ConstantAggregate {
			need = c.FileSizes[0]
		}
	default:
		for _, fs := range c.FileSizes {
			need = max(need, fs)
		}
	}
	if t.FreeBytes > 0 && need > t.FreeBytes {
		return fmt.Errorf("the run needs %s but only %s is free on %s", units.Human(need), units.Human(t.FreeBytes), t.MountPoint)
	}
	if c.TraceDir != "" {
		if err := os.MkdirAll(c.TraceDir, 0o755); err != nil {
			return err
		}
	}
	if c.OffsetLatency {
		for _, n := range []string{"wol.dat", "rwol.dat", "rol.dat", "rrol.dat"} {
			sysio.Remove(n)
		}
	}
	return nil
}

func (e *Engine) runSingle(r *result.Result, stop *stopFlag, warn func(string)) error {
	c := e.Cfg
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if c.PinCPU >= 0 {
		if err := sysio.PinCurrentThread(c.PinCPU); err != nil {
			warn(fmt.Sprintf("-P %d: %v", c.PinCPU, err))
		}
	}
	s, err := newSingle(c, stop, warn)
	if err != nil {
		return err
	}
	defer s.close()
	defer func() {
		if !c.KeepFiles {
			sysio.Remove(c.File)
		}
	}()
	for _, cell := range c.Cells() {
		// Settle the heap and return free memory to the OS now, so neither
		// the collector nor the background scavenger wakes during a pass.
		debug.FreeOSMemory()
		byMetric := map[string][]Pass{}
		var order []string
		var cellErr error
		for run := 1; run <= c.Runs && cellErr == nil; run++ {
			passes, err := s.runCell(cell.FileSize, cell.RecSize, run)
			for _, p := range passes {
				if _, ok := byMetric[p.Metric]; !ok {
					order = append(order, p.Metric)
				}
				byMetric[p.Metric] = append(byMetric[p.Metric], p)
			}
			cellErr = err
		}
		var cells []*result.Cell
		for _, m := range order {
			cl := aggregate(c, m, cell.FileSize, cell.RecSize, byMetric[m])
			r.Cells = append(r.Cells, cl)
		}
		for i := len(r.Cells) - len(order); i < len(r.Cells); i++ {
			cells = append(cells, &r.Cells[i])
		}
		if cellErr != nil && !errors.Is(cellErr, ErrInterrupted) {
			return fmt.Errorf("file %s, record %s: %w", units.Short(cell.FileSize), units.Short(cell.RecSize), cellErr)
		}
		if len(cells) > 0 && e.Ev != nil {
			e.Ev.Cell(cell.FileSize, cell.RecSize, cells)
		}
		if cellErr != nil {
			return cellErr
		}
	}
	return nil
}

// aggregate folds repeated passes of one metric into a result cell.
func aggregate(c *config.Config, metric string, fs, rec int64, ps []Pass) result.Cell {
	cl := result.Cell{Metric: metric, FileSize: fs, RecordSize: rec}
	var tps, opss, els, cpus []float64
	lat := hist.New()
	haveLat := false
	for _, p := range ps {
		sec := float64(p.ElapsedNs) / 1e9
		tps = append(tps, float64(p.Bytes)/sec)
		opss = append(opss, float64(p.Ops)/sec)
		els = append(els, float64(p.ElapsedNs))
		cpus = append(cpus, float64(p.CPUUserNs+p.CPUSysNs)/float64(p.ElapsedNs))
		cl.CPUUserNs += p.CPUUserNs
		cl.CPUSysNs += p.CPUSysNs
		cl.Bytes, cl.Ops = p.Bytes, p.Ops
		if p.Lat != nil {
			lat.Merge(p.Lat)
			haveLat = true
		}
		if p.VerifyErr != nil && cl.Error == "" {
			cl.Error = p.VerifyErr.Error()
			cl.Flags = append(cl.Flags, result.FlagVerifyErr)
		}
		if p.Emulated && !has(cl.Flags, result.FlagEmulated) {
			cl.Flags = append(cl.Flags, result.FlagEmulated)
		}
	}
	cl.CPUUserNs /= int64(len(ps))
	cl.CPUSysNs /= int64(len(ps))
	cl.Throughput = result.NewStat(tps)
	cl.OpsPerSec = result.NewStat(opss)
	cl.ElapsedNs = result.NewStat(els)
	cs := result.NewStat(cpus)
	cl.CPUUtil = &cs
	if haveLat && c.Latency {
		cl.Latency = lat.Summarize(c.Histograms)
	}
	if cl.ElapsedNs.Mean < float64(c.MinReliable) {
		cl.Flags = append(cl.Flags, result.FlagShort)
	}
	if len(ps) >= 2 && cl.Throughput.CV > 0.10 {
		cl.Flags = append(cl.Flags, result.FlagNoisy)
	}
	return cl
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func (e *Engine) runThroughput(r *result.Result, stop *stopFlag, warn func(string)) error {
	c := e.Cfg
	if c.MaxThreads > runtime.NumCPU() {
		warn(fmt.Sprintf("%d workers on %d CPU(s): workers will time-share CPUs, so per-worker rates and the stonewall reflect scheduling as much as storage",
			c.MaxThreads, runtime.NumCPU()))
	}
	tp, err := newTP(c, stop, warn)
	if err != nil {
		return err
	}
	defer tp.close()
	sel := map[config.Group]bool{}
	for _, g := range c.Groups {
		sel[g] = true
	}
	for _, pt := range c.ThroughputPoints() {
		fs, rec := pt.FileSize, pt.RecordSize
		if c.ConstantAggregate {
			fs = max(rec, fs/int64(pt.Workers)/rec*rec)
		}
		for _, key := range config.ThroughputOrder {
			m, _ := config.MetricByKey(key)
			if !sel[m.Group] || (c.NoRetest && m.Retest) {
				continue
			}
			tt, err := tp.runTest(key, pt.Workers, fs, rec)
			if err != nil {
				return err
			}
			r.Throughput = append(r.Throughput, *tt)
			if e.Ev != nil {
				e.Ev.Throughput(&r.Throughput[len(r.Throughput)-1])
			}
			if c.Rest > 0 {
				time.Sleep(c.Rest)
			}
		}
	}
	return nil
}

func newRunID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b)
}

// runCluster drives a distributed throughput run. The loop is the same as
// the local one -- the same tests in the same order, the same stonewall,
// the same ramp from -l to -u -- but each test runs on every node at once
// and the master merges the results.
func (e *Engine) runCluster(r *result.Result, stop *stopFlag, warn func(string)) error {
	c := e.Cfg
	total := e.Cluster.Workers()
	sel := map[config.Group]bool{}
	for _, g := range c.Groups {
		sel[g] = true
	}
	if c.MaxThreads > total {
		return fmt.Errorf("asked for %d workers but the cluster file lists %d", c.MaxThreads, total)
	}
	for _, pt := range c.ThroughputPoints() {
		fs, rec := pt.FileSize, pt.RecordSize
		if c.ConstantAggregate {
			// Split the aggregate across the whole cluster, not per node.
			fs = max(rec, fs/int64(pt.Workers)/rec*rec)
		}
		for _, key := range config.ThroughputOrder {
			if stop.Load() {
				return ErrInterrupted
			}
			m, _ := config.MetricByKey(key)
			if !sel[m.Group] || (c.NoRetest && m.Retest) {
				continue
			}
			tt, err := e.Cluster.RunTest(key, pt.Workers, fs, rec)
			if err != nil {
				return err
			}
			r.Throughput = append(r.Throughput, *tt)
			if e.Ev != nil {
				e.Ev.Throughput(&r.Throughput[len(r.Throughput)-1])
			}
			if c.Rest > 0 {
				time.Sleep(c.Rest)
			}
		}
	}
	return nil
}
