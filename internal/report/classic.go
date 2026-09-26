// Package report renders results: the classic text stream, CSV,
// XLSX with native 3D surface charts, and the interactive HTML report.
package report

import (
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"time"

	"achilles/internal/config"
	"achilles/internal/result"
	"achilles/internal/units"
)

// colW is the width of each value column. Every value is printed with at
// least one leading space, so columns can never fuse the way iozone's
// fixed "%8ld" columns did on fast hardware ("1597288510821524").
const colW = 10

// Classic streams text output in the classic layout (iozone-compatible).
type Classic struct {
	W     io.Writer
	Cfg   *config.Config
	cols  []config.Metric
	began time.Time
	rows  int
}

// Begin prints the banner, options and table header.
func (p *Classic) Begin(r *result.Result) {
	c := p.Cfg
	p.began = time.Now()
	w := p.W
	fmt.Fprintf(w, "\tAchilles: Performance Test of File I/O\n")
	fmt.Fprintf(w, "\t        Version %s (derived from %s)\n", r.Tool.Version, r.Tool.Upstream)
	fmt.Fprintf(w, "\t\tBuild: %s, %s\n\n", r.Tool.Platform, r.Tool.GoVersion)
	fmt.Fprintf(w, "\tRun began: %s\n\n", r.Started.Format("Mon Jan _2 15:04:05 2006"))
	if c.ShowUname {
		fmt.Fprintf(w, "\tMachine = %s %s %s\n", r.Host.Hostname, r.Host.Kernel, r.Host.Arch)
	}
	for _, line := range optionLines(c) {
		fmt.Fprintf(w, "\t%s\n", line)
	}
	fmt.Fprintf(w, "\tCommand line used: %s\n", c.CommandLine)
	switch c.Units {
	case "ops":
		fmt.Fprintf(w, "\tOPS Mode. Output is in operations per second.\n")
	case "usop":
		fmt.Fprintf(w, "\tMicroseconds/op Mode. Output is in microseconds per operation.\n")
	default:
		fmt.Fprintf(w, "\tOutput is in kBytes/sec\n")
	}
	fmt.Fprintf(w, "\tTimer: %s, resolution %.0f ns, %.0f ns per read (intervals are not adjusted)\n",
		r.Env.Timer.Source, r.Env.Timer.ResolutionNs, r.Env.Timer.OverheadNs)
	if c.Purge {
		fmt.Fprintf(w, "\tProcessor cache size set to %d kBytes.\n", c.CacheSize/1024)
		fmt.Fprintf(w, "\tProcessor cache line size set to %d bytes.\n", c.CacheLine)
	}
	fmt.Fprintf(w, "\tFile stride size set to %d * record size.\n", c.Stride)
	fmt.Fprintf(w, "\tData pattern: %s\n", r.Pattern)
	fmt.Fprintf(w, "\tTarget: %s\n", targetLine(r))
	writeClusterBanner(w, r)
	if c.Mode == config.ModeThroughput {
		fmt.Fprintf(w, "\tMin threads = %d\n\tMax threads = %d\n", c.MinThreads, c.MaxThreads)
		fmt.Fprintf(w, "\tThroughput test with %d threads\n", c.MinThreads)
		if len(c.FileSizes) > 1 || len(c.RecordSizes) > 1 {
			// A sweep: say what the grid is rather than only its first point.
			fmt.Fprintf(w, "\tSweeping %s file size(s) x %s record size(s) x %d thread count(s) = %d points\n",
				sizeList(c.FileSizes), sizeList(c.RecordSizes), c.MaxThreads-c.MinThreads+1, len(c.ThroughputPoints()))
		} else {
			fmt.Fprintf(w, "\tEach thread writes a %d kByte file in %d kByte records\n",
				c.FileSizes[0]/1024, c.RecordSizes[0]/1024)
		}
		fmt.Fprintln(w)
		return
	}
	p.cols = c.ColumnMetrics()
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%16s%8s", "", "")
	for _, m := range p.cols {
		fmt.Fprintf(w, "%*s", colW, m.ColTop)
	}
	fmt.Fprintf(w, "\n%16s%8s", "kB", "reclen")
	for _, m := range p.cols {
		fmt.Fprintf(w, "%*s", colW, m.ColBottom)
	}
	fmt.Fprintln(w)
}

func targetLine(r *result.Result) string {
	t := r.Target
	s := t.Path
	var bits []string
	if t.FSType != "" {
		bits = append(bits, t.FSType)
	}
	if d := t.Device; d != nil {
		dev := d.Name
		if d.Model != "" {
			dev += " " + d.Model
		}
		if d.Scheduler != "" {
			dev += ", " + d.Scheduler
		}
		bits = append(bits, "on "+dev)
	}
	if len(bits) > 0 {
		s += " (" + strings.Join(bits, " ") + ")"
	}
	return s
}

func optionLines(c *config.Config) []string {
	var out []string
	switch c.Mode {
	case config.ModeAuto:
		out = append(out, "Auto Mode")
		if len(c.FileSizes) > 0 {
			out = append(out, fmt.Sprintf("Using minimum file size of %d kilobytes.", c.FileSizes[0]/1024),
				fmt.Sprintf("Using maximum file size of %d kilobytes.", c.FileSizes[len(c.FileSizes)-1]/1024))
		}
		if c.SetMinRec {
			out = append(out, fmt.Sprintf("Using Minimum Record Size %d kB", c.MinRec/1024))
		}
		if c.SetMaxRec {
			out = append(out, fmt.Sprintf("Using Maximum Record Size %d kB", c.MaxRec/1024))
		}
		if c.NoCrossover {
			out = append(out, "Cross over of record size disabled.")
		}
	case config.ModeSingle:
		out = append(out, fmt.Sprintf("File size set to %d kB", c.FileSizes[0]/1024),
			fmt.Sprintf("Record Size %d kB", c.RecordSizes[0]/1024))
	}
	if c.Direct {
		out = append(out, "O_DIRECT feature enabled")
	}
	if c.OSync {
		out = append(out, "SYNC Mode. ")
	}
	if c.ODSync {
		out = append(out, "O_DSYNC mode enabled.")
	}
	if c.IncludeFsync {
		out = append(out, "Include fsync in write timing")
	}
	if c.IncludeClose {
		out = append(out, "Include close in write timing")
	}
	if c.Mmap {
		out = append(out, "Using mmap files")
	}
	if c.Msync == "async" {
		out = append(out, "Using msync(MS_ASYNC) on mmap files")
	} else if c.Msync == "sync" {
		out = append(out, "Using msync(MS_SYNC) on mmap files")
	}
	if c.ExcelText || c.XLSXPath != "" {
		out = append(out, "Excel chart generation enabled")
	}
	if c.NoRetest {
		out = append(out, "No retest option selected")
	}
	if !c.Stonewall && c.Mode == config.ModeThroughput {
		out = append(out, "Stonewall disabled")
	}
	if c.Runs > 1 {
		out = append(out, fmt.Sprintf("Each cell measured %d times; values are means", c.Runs))
	}
	if c.Evict {
		out = append(out, "Test files evicted from the page cache before each first-pass read")
	}
	if c.DropCaches {
		out = append(out, "System page cache dropped before each first-pass read")
	}
	if c.Verify {
		out = append(out, "Verify mode: every read is checked (verification time is excluded from timing)")
	}
	if c.Compute > 0 {
		out = append(out, fmt.Sprintf("Compute time %v per op, excluded from timing", c.Compute))
	}
	return out
}

func (p *Classic) value(cl *result.Cell) string {
	switch p.Cfg.Units {
	case "ops":
		return fmt.Sprintf(" %*d", colW-1, int64(cl.OpsPerSec.Mean))
	case "usop":
		us := 0.0
		if cl.Ops > 0 {
			us = cl.ElapsedNs.Mean / 1e3 / float64(cl.Ops)
		}
		return fmt.Sprintf(" %*.2f", colW-1, us)
	}
	return fmt.Sprintf(" %*d", colW-1, int64(cl.Throughput.Mean)>>10)
}

// Cell prints one table row.
func (p *Classic) Cell(fs, rec int64, cells []*result.Cell) {
	by := map[string]*result.Cell{}
	for _, c := range cells {
		by[c.Metric] = c
	}
	fmt.Fprintf(p.W, "%16d%8d", fs/1024, rec/1024)
	for _, m := range p.cols {
		if c := by[m.Key]; c != nil {
			fmt.Fprint(p.W, p.value(c))
		} else {
			fmt.Fprintf(p.W, "%*s", colW, "")
		}
	}
	fmt.Fprintln(p.W)
	p.rows++
}

func (p *Classic) unit() string {
	if p.Cfg.Units == "ops" {
		return "ops/sec"
	}
	return "kB/sec"
}

func (p *Classic) tp(bps float64, ops float64) float64 {
	if p.Cfg.Units == "ops" {
		return ops
	}
	return bps / 1024
}

// Throughput prints one throughput-mode test block.
func (p *Classic) Throughput(t *result.ThroughputTest) {
	m, _ := config.MetricByKey(t.Metric)
	w := p.W
	u := p.unit()
	var opsTotal, opsMin, opsMax float64
	opsMin = math.Inf(1)
	for _, d := range t.WorkerDetail {
		o := float64(d.Ops) / (float64(d.ElapsedNs) / 1e9)
		opsTotal += o
		opsMin = math.Min(opsMin, o)
		opsMax = math.Max(opsMax, o)
	}
	var countedOps int64
	for _, d := range t.WorkerDetail {
		countedOps += d.Ops
	}
	parentOps := float64(countedOps) / (float64(t.ParentNs) / 1e9)
	label := fmt.Sprintf("%2d %s", t.Workers, m.TPName)
	if len(p.Cfg.FileSizes) > 1 || len(p.Cfg.RecordSizes) > 1 {
		fmt.Fprintf(w, "\t[%s file, %s records, %d thread(s)]\n",
			units.Short(t.FileSize), units.Short(t.RecordSize), t.Workers)
	}
	fmt.Fprintf(w, "\tChildren see throughput for %s \t= %12.2f %s\n", label, p.tp(t.ChildrenBps, opsTotal), u)
	fmt.Fprintf(w, "\tParent sees throughput for %s \t= %12.2f %s\n", label, p.tp(t.ParentBps, parentOps), u)
	fmt.Fprintf(w, "\tMin throughput per thread \t\t\t= %12.2f %s \n", p.tp(t.MinBps, opsMin), u)
	fmt.Fprintf(w, "\tMax throughput per thread \t\t\t= %12.2f %s\n", p.tp(t.MaxBps, opsMax), u)
	fmt.Fprintf(w, "\tAvg throughput per thread \t\t\t= %12.2f %s\n", p.tp(t.AvgBps, opsTotal/float64(t.Workers)), u)
	fmt.Fprintf(w, "\tMin xfer \t\t\t\t\t= %12.2f kB\n", float64(t.MinXferBytes)/1024)
	// In a cluster the aggregate can hide one slow machine, so each node's
	// share is printed alongside it.
	for _, n := range nodeTotals(t) {
		fmt.Fprintf(w, "\t  %-20s %2d worker(s) \t\t= %12.2f %s\n", n.name, n.workers, p.tp(n.bps, n.ops), u)
	}
	if p.Cfg.CPUUtil {
		var cpu int64
		for _, d := range t.WorkerDetail {
			cpu += d.CPUUserNs + d.CPUSysNs
		}
		fmt.Fprintf(w, "\tCPU Utilization: Wall time %8.3f    CPU time %8.3f    CPU utilization %6.2f %%\n",
			float64(t.ParentNs)/1e9, float64(cpu)/1e9, t.CPUUtil*100)
	}
	if t.Latency != nil {
		fmt.Fprintf(w, "\tLatency per op: p50 %s  p99 %s  p99.9 %s  max %s\n",
			dur(t.Latency.P50), dur(t.Latency.P99), dur(t.Latency.P999), dur(float64(t.Latency.MaxNs)))
	}
	if p.Cfg.ShowChildBytes {
		for _, d := range t.WorkerDetail {
			fmt.Fprintf(w, "\tChild[%d] xfer count = %12.2f kB, Throughput = %12.2f kB/sec, completion %5.1f%%%s\n",
				d.ID, float64(d.Bytes)/1024, d.Throughput/1024, d.Completion*100, map[bool]string{true: " (stonewalled)"}[d.Stonewalled])
		}
	}
	for _, msg := range t.Warnings {
		fmt.Fprintf(w, "\tWarning: %s\n", msg)
	}
	fmt.Fprintln(w)
}

// Warn prints an inline warning.
func (p *Classic) Warn(msg string) {
	fmt.Fprintf(p.W, "\tWarning: %s\n", msg)
}

// End prints the completion line, the -R report and a findings summary.
func (p *Classic) End(r *result.Result) {
	w := p.W
	if r.Interrupted {
		fmt.Fprintf(w, "\n\tInterrupted: results below cover the %d completed cells.\n", p.rows)
	}
	fmt.Fprintf(w, "\nachilles test complete.\n")
	if p.Cfg.ExcelText {
		if p.Cfg.Mode == config.ModeThroughput {
			ExcelThroughput(w, r, p.Cfg.Units)
		} else {
			ExcelText(w, r, p.Cfg.Units)
		}
	}
	if len(r.Findings) > 0 {
		fmt.Fprintf(w, "\nFindings:\n")
		for _, f := range r.Findings {
			fmt.Fprintf(w, "  [%s] %s\n", f.Severity, f.Title)
			fmt.Fprintf(w, "%s", wrap(f.Detail, 76, "      "))
		}
	}
	fmt.Fprintf(w, "\nElapsed %s.\n", time.Since(p.began).Round(time.Second))
}

// wrap folds text to width with an indent, for readable findings.
func wrap(s string, width int, indent string) string {
	var b strings.Builder
	line := indent
	for _, word := range strings.Fields(s) {
		if len(line)+len(word)+1 > width && len(line) > len(indent) {
			b.WriteString(line + "\n")
			line = indent
		}
		if len(line) > len(indent) {
			line += " "
		}
		line += word
	}
	if len(line) > len(indent) {
		b.WriteString(line + "\n")
	}
	return b.String()
}

func dur(ns float64) string {
	switch {
	case ns >= 1e9:
		return fmt.Sprintf("%.2fs", ns/1e9)
	case ns >= 1e6:
		return fmt.Sprintf("%.2fms", ns/1e6)
	case ns >= 1e3:
		return fmt.Sprintf("%.1fus", ns/1e3)
	}
	return fmt.Sprintf("%.0fns", ns)
}

// ExcelText writes iozone's -R report: one matrix per metric, quoted
// record sizes across, quoted file sizes down, zeros where auto mode's
// crossover skipped a cell.
func ExcelText(w io.Writer, r *result.Result, unitMode string) {
	cfg := r.Config
	fmt.Fprintf(w, "\nExcel output is below:\n")
	cells := cfg.Cells()
	for _, m := range r.Metrics {
		if r.Lookup(m.Key, cells[0].FileSize, cells[0].RecSize) == nil && !anyCell(r, m.Key) {
			continue
		}
		title := m.Excel
		if unitMode == "ops" {
			title = strings.Replace(title, "report", "report (ops/sec)", 1)
		}
		fmt.Fprintf(w, "\n%q\n", title)
		fmt.Fprintf(w, "      ")
		for _, rec := range cfg.RecordSizes {
			fmt.Fprintf(w, "  \"%d\"", rec/1024)
		}
		fmt.Fprintln(w)
		for _, fs := range cfg.FileSizes {
			fmt.Fprintf(w, "\"%d\"  ", fs/1024)
			for _, rec := range cfg.RecordSizes {
				if rec > fs {
					break
				}
				v := int64(0)
				if c := r.Lookup(m.Key, fs, rec); c != nil {
					switch unitMode {
					case "ops":
						v = int64(c.OpsPerSec.Mean)
					case "usop":
						if c.Ops > 0 {
							v = int64(c.ElapsedNs.Mean / 1e3 / float64(c.Ops))
						}
					default:
						v = int64(c.Throughput.Mean) >> 10
					}
				}
				fmt.Fprintf(w, " %d ", v)
			}
			fmt.Fprintln(w)
		}
	}
	if cfg.CPUUtil {
		for _, m := range r.Metrics {
			if !anyCell(r, m.Key) {
				continue
			}
			fmt.Fprintf(w, "\n\"%s CPU utilization report (Zero values should be ignored)\"\n", strings.TrimSuffix(m.Excel, " report"))
			fmt.Fprintf(w, "      ")
			for _, rec := range cfg.RecordSizes {
				fmt.Fprintf(w, "  \"%d\"", rec/1024)
			}
			fmt.Fprintln(w)
			for _, fs := range cfg.FileSizes {
				fmt.Fprintf(w, "\"%d\"  ", fs/1024)
				for _, rec := range cfg.RecordSizes {
					if rec > fs {
						break
					}
					v := 0.0
					if c := r.Lookup(m.Key, fs, rec); c != nil && c.CPUUtil != nil {
						v = c.CPUUtil.Mean * 100
					}
					fmt.Fprintf(w, " %.2f ", v)
				}
				fmt.Fprintln(w)
			}
		}
	}
}

// ExcelThroughput writes iozone's throughput-mode -R matrix: tests down,
// worker counts across.
func ExcelThroughput(w io.Writer, r *result.Result, unitMode string) {
	var counts []int
	seen := map[int]bool{}
	for _, t := range r.Throughput {
		if !seen[t.Workers] {
			seen[t.Workers] = true
			counts = append(counts, t.Workers)
		}
	}
	u := "kB/sec"
	if unitMode == "ops" {
		u = "ops/sec"
	}
	fmt.Fprintf(w, "\n\"Throughput report Y-axis is type of test X-axis is number of processes\"\n")
	fmt.Fprintf(w, "\"Record size = %d kBytes \"\n", r.Config.RecordSizes[0]/1024)
	fmt.Fprintf(w, "\"Output is in %s\"\n\n", u)
	for _, key := range config.ThroughputOrder {
		m, _ := config.MetricByKey(key)
		var row []string
		for _, n := range counts {
			for _, t := range r.Throughput {
				if t.Metric == key && t.Workers == n {
					v := t.ChildrenBps / 1024
					if unitMode == "ops" {
						var ops float64
						for _, d := range t.WorkerDetail {
							ops += float64(d.Ops) / (float64(d.ElapsedNs) / 1e9)
						}
						v = ops
					}
					row = append(row, fmt.Sprintf("%.2f", v))
				}
			}
		}
		if len(row) > 0 {
			fmt.Fprintf(w, "\"  %s  \"  %s \n", m.TPExcel, strings.Join(row, " "))
		}
	}
	fmt.Fprintln(w)
}

func anyCell(r *result.Result, key string) bool {
	for _, c := range r.Cells {
		if c.Metric == key {
			return true
		}
	}
	return false
}

// Stderr is where progress for non-classic modes goes.
var Stderr io.Writer = os.Stderr

// Platform is GOOS-GOARCH for banners.
func Platform() string { return runtime.GOOS + "-" + runtime.GOARCH }

var _ = units.Human

// nodeShare is one machine's contribution to a cluster test.
type nodeShare struct {
	name    string
	workers int
	bps     float64
	ops     float64
}

// nodeTotals groups a test's workers by node, in first-seen (cluster-file)
// order. It returns nothing for a single-machine run, so ordinary output is
// unchanged.
func nodeTotals(t *result.ThroughputTest) []nodeShare {
	var out []nodeShare
	at := map[string]int{}
	for _, d := range t.WorkerDetail {
		if d.Node == "" {
			return nil
		}
		i, ok := at[d.Node]
		if !ok {
			i = len(out)
			at[d.Node] = i
			out = append(out, nodeShare{name: d.Node})
		}
		out[i].workers++
		out[i].bps += d.Throughput
		if d.ElapsedNs > 0 {
			out[i].ops += float64(d.Ops) / (float64(d.ElapsedNs) / 1e9)
		}
	}
	if len(out) < 2 {
		return nil // a single-node test needs no breakdown
	}
	return out
}

// writeClusterBanner lists the machines in a distributed run. Each node
// describes its own filesystem and hardware, because in a cluster they are
// frequently not the same, and a node that differs is usually the reason a
// number looks wrong.
func writeClusterBanner(w io.Writer, r *result.Result) {
	if len(r.Nodes) == 0 {
		return
	}
	total := 0
	for _, n := range r.Nodes {
		total += n.Workers
	}
	fmt.Fprintf(w, "\tCluster: %d workers on %d node(s)\n", total, len(r.Nodes))
	for _, n := range r.Nodes {
		where := n.FSType
		if n.Device != "" {
			where += " on " + n.Device
		}
		if where == "" {
			where = "unknown filesystem"
		}
		parts := []string{fmt.Sprintf("%d worker(s)", n.Workers), n.Platform}
		if n.CPUs > 0 {
			parts = append(parts, fmt.Sprintf("%d CPU", n.CPUs))
		}
		if n.MemBytes > 0 {
			parts = append(parts, units.Human(n.MemBytes)+" RAM")
		}
		parts = append(parts, where)
		if n.RTTNs > 0 {
			parts = append(parts, fmt.Sprintf("rtt %s, clock %s", shortNs(n.RTTNs), signedNs(n.ClockSkewNs)))
		}
		fmt.Fprintf(w, "\t  %-14s %s\n", n.Name, strings.Join(parts, ", "))
		if n.WorkDir != "" {
			fmt.Fprintf(w, "\t  %-14s   %s on %s\n", "", n.WorkDir, n.Host)
		}
	}
}

// shortNs prints a small duration at a scale a reader can use.
func shortNs(ns int64) string {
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

func signedNs(ns int64) string {
	if ns < 0 {
		return "-" + shortNs(-ns)
	}
	return "+" + shortNs(ns)
}

// sizeList renders a sweep axis compactly for the banner.
func sizeList(v []int64) string {
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = units.Short(x)
	}
	return strings.Join(parts, ",")
}
