// Package analysis turns a result into findings: the observations an
// experienced engineer makes when reading a benchmark surface, and the
// warnings about what a run did and did not measure.
package analysis

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"achilles/internal/config"
	"achilles/internal/datagen"
	"achilles/internal/result"
	"achilles/internal/sysinfo"
	"achilles/internal/units"
)

// Analyze returns findings, most important first.
func Analyze(r *result.Result) []result.Finding {
	var out []result.Finding
	add := func(sev, metric, title, detail string) {
		out = append(out, result.Finding{Severity: sev, Metric: metric, Title: title, Detail: detail})
	}
	c := r.Config
	if c == nil {
		return nil
	}

	if r.Interrupted {
		add("notice", "", "The run was interrupted.", "Only completed cells are included.")
	}
	scope(r, add)
	environment(r, add)
	if len(r.Cells) > 0 {
		quality(r, add)
		cliffFindings(r, add)
		saturation(r, add)
		rewriteCost(r, add)
		randomPenalty(r, add)
	}
	if len(r.Throughput) > 0 {
		scaling(r, add)
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].Severity) < rank(out[j].Severity) })
	return out
}

func rank(s string) int {
	switch s {
	case "warning":
		return 0
	case "notice":
		return 1
	}
	return 2
}

type adder func(sev, metric, title, detail string)

// scope: did this run measure the device or the page cache?
func scope(r *result.Result, add adder) {
	c := r.Config
	if c.Direct {
		return
	}
	ws := int64(0)
	for _, f := range c.FileSizes {
		ws = max(ws, f)
	}
	if c.Mode == config.ModeThroughput {
		ws = c.FileSizes[0] * int64(c.MaxThreads)
		if c.ConstantAggregate {
			ws = c.FileSizes[0]
		}
	}
	avail, total := r.Host.MemAvailable, r.Host.MemTotal
	if avail <= 0 {
		return
	}
	dev := "the storage device"
	if d := r.Target.Device; d != nil {
		dev = d.Name
	}
	switch {
	case ws < avail/2:
		add("warning", "", "Everything fit in the page cache.",
			fmt.Sprintf("The largest working set was %s and %s of memory was available, so reads came from RAM and writes were absorbed by the page cache. "+
				"These numbers describe memory bandwidth and kernel overhead, not %s. To measure the device, add -I (O_DIRECT), or extend the sweep to at least %s (2x RAM) with -g.",
				units.Human(ws), units.Human(avail), dev, units.Human(2*total)))
	case ws < 2*total:
		add("notice", "", "The largest files were only partly beyond the page cache.",
			fmt.Sprintf("The largest working set (%s) is below 2x RAM (%s). The right edge of the surface mixes cache hits with device I/O; use -I or a larger -g for device-only numbers.",
				units.Human(ws), units.Human(2*total)))
	}
	if !c.IncludeFsync && !c.OSync && !c.ODSync {
		hasWrite := false
		for _, m := range r.Metrics {
			if m.Kind == "write" {
				hasWrite = true
			}
		}
		if hasWrite {
			add("notice", "", "Write timing excludes the flush.",
				"Without -e (or -o), a write test ends when data reaches the page cache; the fsync that follows is untimed. That matches iozone's default, and is why write throughput can exceed the device's speed.")
		}
	}
}

func environment(r *result.Result, add adder) {
	t := r.Target
	fs := strings.ToLower(t.FSType)
	opts := strings.ToLower(t.MountOptions + "," + t.SuperOptions)
	c := r.Config
	switch {
	case fs == "tmpfs" || fs == "ramfs":
		add("warning", "", "The target is "+fs+".", "There is no block device behind it; every number here is a memory-copy benchmark.")
	case fs == "overlay":
		add("notice", "", "The target is an overlay filesystem.", "Copy-up and layer lookups add cost; benchmark the underlying filesystem directly for device numbers.")
	case fs == "nfs" || fs == "nfs4" || fs == "cifs" || fs == "smb2" || fs == "ceph" || strings.HasPrefix(fs, "fuse") || fs == "9p":
		add("notice", "", "The target is a network or userspace filesystem ("+t.FSType+").",
			"Results include client caching, the network and the server. Use --evict or -I if the client supports it, and look at the throughput-mode parent figures.")
	}
	compressing := fs == "zfs" || fs == "bcachefs" || strings.Contains(opts, "compress")
	if k := c.Pattern.Kind; k == datagen.Classic || k == datagen.Zero {
		sev, extra := "notice", "Results are only comparable to storage that neither compresses nor deduplicates."
		if compressing {
			sev, extra = "warning", fmt.Sprintf("%s compresses data, so these results mostly measure the compressor.", t.FSType)
		}
		add(sev, "", fmt.Sprintf("Data pattern %q is highly compressible.", c.Pattern.String()),
			"iozone 3.397's buffers are zero pages with an 8-byte marker: about 660:1 compressible and fully dedupable. "+extra)
	}
	if d := t.Device; d != nil && d.Rotational != nil && *d.Rotational && strings.Contains(strings.ToLower(d.Model), "virtio") {
		add("info", "", "The virtual disk reports itself as rotational.",
			"virtio-blk cannot tell the guest what backs it, so the kernel sees rotational=1 and applies spinning-disk heuristics. Keep that in mind when interpreting random I/O.")
	}
	if r.Env.Timer.ResolutionNs > 1000 {
		add("warning", "", "The timer is coarse.",
			fmt.Sprintf("Clock resolution is %.0f ns; short cells cannot be measured meaningfully.", r.Env.Timer.ResolutionNs))
	}
	if r.Env.CPUScope != "thread" {
		add("info", "", "CPU accounting is per process on this platform.", "CPU utilization includes Go runtime threads, so it slightly overstates the benchmark's own cost.")
	}
}

func quality(r *result.Result, add adder) {
	short, noisy, verify := 0, 0, 0
	var worstNoisy *result.Cell
	for i := range r.Cells {
		cl := &r.Cells[i]
		for _, f := range cl.Flags {
			switch f {
			case result.FlagShort:
				short++
			case result.FlagNoisy:
				noisy++
				if worstNoisy == nil || cl.Throughput.CV > worstNoisy.Throughput.CV {
					worstNoisy = cl
				}
			case result.FlagVerifyErr:
				verify++
			}
		}
	}
	n := len(r.Cells)
	if verify > 0 {
		add("warning", "", fmt.Sprintf("Data verification failed in %d measurements.", verify),
			"Reads returned data that does not match what was written. Treat the storage stack as suspect before trusting any number; the JSON records the first mismatch per cell.")
	}
	if short > 0 {
		add("notice", "", fmt.Sprintf("%d of %d measurements ran for less than %v.", short, n, r.Config.MinReliable),
			"At that length a single interrupt or page fault moves the result by tens of percent. They are drawn hatched in the report; read them as order-of-magnitude, or add --runs 3 to see their spread.")
	}
	if noisy > 0 && worstNoisy != nil {
		add("notice", worstNoisy.Metric, fmt.Sprintf("%d measurements varied by more than 10%% between runs.", noisy),
			fmt.Sprintf("The worst was %s at %s file / %s record (CV %.0f%%). Background activity or thermal effects are likely; quiesce the host or add runs.",
				metricName(worstNoisy.Metric), units.Short(worstNoisy.FileSize), units.Short(worstNoisy.RecordSize), worstNoisy.Throughput.CV*100))
	}
}

func metricName(k string) string {
	if m, ok := config.MetricByKey(k); ok {
		return m.Name
	}
	return k
}

// cliff is a sustained throughput drop between consecutive file sizes.
type cliff struct {
	metric   config.Metric
	from, to int64
	ratio    float64 // median over record sizes tested at both sizes
	bound    *sysinfo.Boundary
}

// reliable returns throughput by (file size, record size), skipping cells
// too short to trust.
func reliable(r *result.Result, key string) map[[2]int64]float64 {
	out := map[[2]int64]float64{}
	for _, cl := range r.Cells {
		if cl.Metric != key || cl.Throughput.Mean <= 0 || has(cl.Flags, result.FlagShort) {
			continue
		}
		out[[2]int64{cl.FileSize, cl.RecordSize}] = cl.Throughput.Mean
	}
	return out
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// medianRatio compares two file sizes over the record sizes both have.
func medianRatio(v map[[2]int64]float64, recs []int64, a, b int64) (float64, int) {
	var rs []float64
	for _, rec := range recs {
		ya, okA := v[[2]int64{a, rec}]
		yb, okB := v[[2]int64{b, rec}]
		if okA && okB {
			rs = append(rs, yb/ya)
		}
	}
	if len(rs) == 0 {
		return 0, 0
	}
	sort.Float64s(rs)
	return rs[len(rs)/2], len(rs)
}

func findCliffs(r *result.Result, m config.Metric) []cliff {
	v := reliable(r, m.Key)
	fs, recs := r.Config.FileSizes, r.Config.RecordSizes
	minCommon := 2
	if len(recs) == 1 {
		minCommon = 1
	}
	var out []cliff
	for i := 0; i+1 < len(fs); i++ {
		ratio, n := medianRatio(v, recs, fs[i], fs[i+1])
		if n < minCommon || ratio > 0.65 {
			continue
		}
		// The new level must hold one step further; at the edge of the
		// sweep, only a large drop counts.
		if i+2 < len(fs) {
			if later, n2 := medianRatio(v, recs, fs[i], fs[i+2]); n2 >= minCommon && later > 0.8 {
				continue
			}
		} else if ratio > 0.5 {
			continue
		}
		c := cliff{metric: m, from: fs[i], to: fs[i+1], ratio: ratio}
		mid := math.Sqrt(float64(fs[i]) * float64(fs[i+1]))
		best := 1.5
		for j := range r.Boundaries {
			b := &r.Boundaries[j]
			if b.Applies != "all" && b.Applies != m.Kind {
				continue
			}
			if d := math.Abs(math.Log2(float64(b.Bytes) / mid)); d <= best {
				best, c.bound = d, b
			}
		}
		out = append(out, c)
	}
	// Keep the steepest step per metric per cause.
	keep := map[string]cliff{}
	var order []string
	for _, c := range out {
		k := "?" + units.Short(c.from)
		if c.bound != nil {
			k = c.bound.Name
		}
		if prev, ok := keep[k]; !ok || c.ratio < prev.ratio {
			if !ok {
				order = append(order, k)
			}
			keep[k] = c
		}
	}
	var res []cliff
	for _, k := range order {
		res = append(res, keep[k])
	}
	return res
}

// cliffFindings groups cliffs by cause so one cache boundary produces one
// finding, however many tests it affects.
func cliffFindings(r *result.Result, add adder) {
	groups := map[string][]cliff{}
	var order []string
	for _, m := range r.Metrics {
		for _, c := range findCliffs(r, m) {
			k := "unexplained " + units.Short(c.from) + ">" + units.Short(c.to)
			if c.bound != nil {
				k = c.bound.Name
			}
			if _, ok := groups[k]; !ok {
				order = append(order, k)
			}
			groups[k] = append(groups[k], c)
		}
	}
	for _, k := range order {
		cs := groups[k]
		lo, hi := 1.0, 0.0
		var names, parts []string
		for _, c := range cs {
			drop := 1 - c.ratio
			lo, hi = math.Min(lo, drop), math.Max(hi, drop)
			names = append(names, c.metric.Name)
			parts = append(parts, fmt.Sprintf("%s %.0f%% (%s to %s)", c.metric.Name, drop*100, units.Short(c.from), units.Short(c.to)))
		}
		who, verb := names[0], "falls"
		switch {
		case len(names) == 2:
			who, verb = names[0]+" and "+strings.ToLower(names[1]), "fall"
		case len(names) == 3:
			who, verb = names[0]+", "+strings.ToLower(names[1])+" and "+strings.ToLower(names[2]), "fall"
		case len(names) > 3:
			who, verb = fmt.Sprintf("%s, %s and %d more tests", names[0], strings.ToLower(names[1]), len(names)-2), "fall"
		}
		pct := fmt.Sprintf("%.0f%%", hi*100)
		if hi-lo >= 0.05 {
			pct = fmt.Sprintf("%.0f-%.0f%%", lo*100, hi*100)
		}
		metric := ""
		if len(cs) == 1 {
			metric = cs[0].metric.Key
		}
		detail := "Median change across record sizes: " + strings.Join(parts, "; ") + ". "
		b := cs[0].bound
		allReads := true
		for _, c := range cs {
			if c.metric.Kind != "read" {
				allReads = false
			}
		}
		switch {
		case b == nil && allReads:
			why := "Likely causes are CPU cache the host does not report accurately (a virtual machine sees the host's full L3 but shares it with other tenants), TLB reach, or background activity."
			if r.Host.Hypervisor == "" {
				why = "Likely causes are TLB reach, NUMA placement, or background activity."
			}
			add("notice", metric, fmt.Sprintf("%s %s %s with no cache boundary to explain it.", who, verb, pct),
				detail+"No CPU cache or memory limit reported by this host sits near this file size. "+why+" Confirm with --runs 3.")
		case b == nil:
			add("notice", metric, fmt.Sprintf("%s %s %s with no cache boundary to explain it.", who, verb, pct),
				detail+"No CPU cache or memory limit on this host sits near this file size. Look for device behaviour (an SLC write cache filling, thermal throttling) or background activity, and confirm with --runs 3.")
		case b.Name == "dirty limit":
			add("info", metric, fmt.Sprintf("%s %s %s past the kernel's dirty-page limit.", who, verb, pct),
				detail+fmt.Sprintf("Once a writer has more than about %s dirty (vm.dirty_ratio), balance_dirty_pages() throttles it to writeback speed. Everything left of this line is memory speed.", units.Human(b.Bytes)))
		case b.Name == "page cache":
			add("info", metric, fmt.Sprintf("%s %s %s once files outgrow the page cache.", who, verb, pct),
				detail+fmt.Sprintf("About %s was available for caching; beyond it reads come from the device. Right of this line is the device's real speed.", units.Human(b.Bytes)))
		default:
			add("info", metric, fmt.Sprintf("%s %s %s as files outgrow the %s cache.", who, verb, pct, b.Name),
				detail+fmt.Sprintf("The %s CPU cache holds %s. Smaller files are re-read from %s; larger ones stream from the next level down, so this edge is CPU-cache behaviour, not storage.", b.Name, units.Human(b.Bytes), b.Name))
		}
	}
}

// saturation: at the largest file size, where does throughput stop
// improving with record size?
func saturation(r *result.Result, add adder) {
	for _, key := range []string{"write", "read", "randread", "randwrite"} {
		m, ok := config.MetricByKey(key)
		if !ok {
			continue
		}
		var fs int64
		for _, cl := range r.Cells {
			if cl.Metric == key {
				fs = max(fs, cl.FileSize)
			}
		}
		var recs []int64
		var vals []float64
		for _, rs := range r.Config.RecordSizes {
			if cl := r.Lookup(key, fs, rs); cl != nil {
				recs = append(recs, rs)
				vals = append(vals, cl.Throughput.Mean)
			}
		}
		if len(recs) < 4 {
			continue
		}
		peak, peakI := 0.0, 0
		for i, v := range vals {
			if v > peak {
				peak, peakI = v, i
			}
		}
		knee := peakI
		for i, v := range vals {
			if v >= 0.9*peak {
				knee = i
				break
			}
		}
		if knee == 0 {
			continue
		}
		add("info", key, fmt.Sprintf("%s at %s files saturates at %s records.", m.Name, units.Short(fs), units.Short(recs[knee])),
			fmt.Sprintf("Peak %s at %s records; %s records reach %.0f%% of that. Below the knee, per-call overhead dominates, so small-record workloads on this system are syscall-bound.",
				units.Rate(peak), units.Short(recs[peakI]), units.Short(recs[0]), vals[0]/peak*100))
	}
}

func medianAt(r *result.Result, key string, fs int64) float64 {
	var v []float64
	for _, cl := range r.Cells {
		if cl.Metric == key && cl.FileSize == fs {
			v = append(v, cl.Throughput.Mean)
		}
	}
	if len(v) == 0 {
		return 0
	}
	sort.Float64s(v)
	return v[len(v)/2]
}

func largest(r *result.Result, key string) int64 {
	var fs int64
	for _, cl := range r.Cells {
		if cl.Metric == key {
			fs = max(fs, cl.FileSize)
		}
	}
	return fs
}

// rewriteCost: first writes allocate blocks and update metadata; rewrites
// overwrite in place.
func rewriteCost(r *result.Result, add adder) {
	fs := largest(r, "write")
	w, rw := medianAt(r, "write", fs), medianAt(r, "rewrite", fs)
	if w <= 0 || rw <= 0 {
		return
	}
	if ratio := rw / w; ratio > 1.3 {
		add("info", "write", fmt.Sprintf("Rewrite is %.1fx faster than the initial write at %s.", ratio, units.Short(fs)),
			fmt.Sprintf("The difference is block allocation and metadata work: about %.0f%% of initial-write time goes to it. Workloads that append new files pay this cost; in-place updates do not.", (1-1/ratio)*100))
	}
}

func randomPenalty(r *result.Result, add adder) {
	fs := largest(r, "randread")
	var rec int64 = math.MaxInt64
	for _, cl := range r.Cells {
		if cl.Metric == "randread" && cl.FileSize == fs {
			rec = min(rec, cl.RecordSize)
		}
	}
	rr, sq := r.Lookup("randread", fs, rec), r.Lookup("read", fs, rec)
	if rr == nil || sq == nil || sq.Throughput.Mean <= 0 {
		return
	}
	ratio := rr.Throughput.Mean / sq.Throughput.Mean
	if ratio < 0.5 {
		add("info", "randread", fmt.Sprintf("Random %s reads run at %.0f%% of sequential speed at %s.", units.Short(rec), ratio*100, units.Short(fs)),
			"Sequential reads benefit from readahead and large device requests; random reads pay full per-request latency. The gap is the value of readahead on this stack.")
	}
}

func scaling(r *result.Result, add adder) {
	byMetric := map[string]map[int]float64{}
	for _, t := range r.Throughput {
		if byMetric[t.Metric] == nil {
			byMetric[t.Metric] = map[int]float64{}
		}
		byMetric[t.Metric][t.Workers] = t.ChildrenBps
	}
	for _, key := range config.ThroughputOrder {
		pts := byMetric[key]
		if len(pts) < 3 {
			continue
		}
		var ns []int
		for n := range pts {
			ns = append(ns, n)
		}
		sort.Ints(ns)
		peakN, peak := ns[0], 0.0
		for _, n := range ns {
			if pts[n] > peak {
				peak, peakN = pts[n], n
			}
		}
		base := pts[ns[0]] / float64(ns[0])
		eff := peak / (base * float64(peakN))
		add("info", key, fmt.Sprintf("%s scales to %d threads (%.0f%% efficiency).", metricName(key), peakN, eff*100),
			fmt.Sprintf("Aggregate peaks at %s with %d threads; beyond that, extra threads add contention rather than throughput.", units.Rate(peak), peakN))
	}
}
