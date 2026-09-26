// Package compare diffs two results cell by cell, separating real changes
// from noise, for regression gating in CI or before/after tuning.
package compare

import (
	"fmt"
	"io"
	"math"
	"sort"

	"achilles/internal/config"
	"achilles/internal/result"
	"achilles/internal/units"
)

// Delta is one matched measurement.
type Delta struct {
	Metric      string  `json:"metric"`
	FileSize    int64   `json:"file_size,omitempty"`
	RecordSize  int64   `json:"record_size,omitempty"`
	Workers     int     `json:"workers,omitempty"`
	Base        float64 `json:"base_bps"`
	Cand        float64 `json:"new_bps"`
	Pct         float64 `json:"change_pct"`
	NoisePct    float64 `json:"noise_pct,omitempty"` // 2x combined relative stddev, when runs >= 2
	Significant bool    `json:"significant"`
	Unreliable  bool    `json:"unreliable,omitempty"` // a side ran shorter than the reliability threshold
}

// Summary aggregates one test.
type Summary struct {
	Metric       string  `json:"metric"`
	Cells        int     `json:"cells"`
	GeoMeanPct   float64 `json:"geomean_change_pct"`
	Regressions  int     `json:"regressions"`
	Improvements int     `json:"improvements"`
	Worst        *Delta  `json:"worst,omitempty"`
	Best         *Delta  `json:"best,omitempty"`
}

// Report is the outcome of a comparison.
type Report struct {
	Threshold float64   `json:"threshold_pct"`
	Deltas    []Delta   `json:"deltas"`
	Summaries []Summary `json:"summaries"`
	Unmatched int       `json:"unmatched"`
	Warnings  []string  `json:"warnings,omitempty"`
	base      *result.Result
	cand      *result.Result
}

// Compare diffs cand against base. threshold is in percent.
func Compare(base, cand *result.Result, threshold float64) *Report {
	rep := &Report{Threshold: threshold, base: base, cand: cand}
	rep.Warnings = comparability(base, cand)
	for _, c := range cand.Cells {
		b := base.Lookup(c.Metric, c.FileSize, c.RecordSize)
		if b == nil || b.Throughput.Mean <= 0 {
			rep.Unmatched++
			continue
		}
		d := Delta{Metric: c.Metric, FileSize: c.FileSize, RecordSize: c.RecordSize,
			Base: b.Throughput.Mean, Cand: c.Throughput.Mean}
		d.Pct = (d.Cand/d.Base - 1) * 100
		if b.Throughput.N >= 2 && c.Throughput.N >= 2 {
			d.NoisePct = 2 * 100 * math.Hypot(b.Throughput.CV, c.Throughput.CV)
		}
		d.Unreliable = has(b.Flags, result.FlagShort) || has(c.Flags, result.FlagShort)
		d.Significant = !d.Unreliable && math.Abs(d.Pct) >= threshold && math.Abs(d.Pct) >= d.NoisePct
		rep.Deltas = append(rep.Deltas, d)
	}
	for _, t := range cand.Throughput {
		var bt *result.ThroughputTest
		for i := range base.Throughput {
			if base.Throughput[i].Metric == t.Metric && base.Throughput[i].Workers == t.Workers {
				bt = &base.Throughput[i]
			}
		}
		if bt == nil || bt.ChildrenBps <= 0 {
			rep.Unmatched++
			continue
		}
		d := Delta{Metric: t.Metric, Workers: t.Workers, Base: bt.ChildrenBps, Cand: t.ChildrenBps}
		d.Pct = (d.Cand/d.Base - 1) * 100
		d.Significant = math.Abs(d.Pct) >= threshold
		rep.Deltas = append(rep.Deltas, d)
	}
	rep.summarize()
	return rep
}

func has(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// comparability lists differences that make a comparison misleading.
func comparability(a, b *result.Result) []string {
	var w []string
	ca, cb := a.Config, b.Config
	if ca.PatternName != cb.PatternName {
		w = append(w, fmt.Sprintf("data patterns differ (%s vs %s); compressing or deduplicating storage will see different work", ca.PatternName, cb.PatternName))
	}
	if ca.Direct != cb.Direct {
		w = append(w, "one run used O_DIRECT (-I) and the other did not; they measure different paths")
	}
	if ca.IncludeFsync != cb.IncludeFsync || ca.IncludeClose != cb.IncludeClose {
		w = append(w, "flush/close timing (-e/-c) differs between runs")
	}
	if a.Target.FSType != b.Target.FSType {
		w = append(w, fmt.Sprintf("filesystems differ (%s vs %s)", a.Target.FSType, b.Target.FSType))
	}
	if a.Host.Hostname != b.Host.Hostname {
		w = append(w, fmt.Sprintf("different hosts (%s vs %s)", a.Host.Hostname, b.Host.Hostname))
	}
	if ca.Runs < 2 || cb.Runs < 2 {
		w = append(w, "at least one run has a single repetition per cell, so noise cannot be estimated; use --runs 3 for regression gating")
	}
	return w
}

func (r *Report) summarize() {
	by := map[string][]*Delta{}
	var order []string
	for i := range r.Deltas {
		d := &r.Deltas[i]
		if _, ok := by[d.Metric]; !ok {
			order = append(order, d.Metric)
		}
		by[d.Metric] = append(by[d.Metric], d)
	}
	for _, m := range order {
		ds := by[m]
		s := Summary{Metric: m}
		var logSum float64
		n := 0
		for _, d := range ds {
			if d.Unreliable {
				continue
			}
			n++
			logSum += math.Log(d.Cand / d.Base)
			if d.Significant && d.Pct < 0 {
				s.Regressions++
			}
			if d.Significant && d.Pct > 0 {
				s.Improvements++
			}
			if s.Worst == nil || d.Pct < s.Worst.Pct {
				s.Worst = d
			}
			if s.Best == nil || d.Pct > s.Best.Pct {
				s.Best = d
			}
		}
		s.Cells = n
		if n > 0 {
			s.GeoMeanPct = (math.Exp(logSum/float64(n)) - 1) * 100
		}
		r.Summaries = append(r.Summaries, s)
	}
}

// Regressions counts significant slowdowns.
func (r *Report) Regressions() int {
	n := 0
	for _, s := range r.Summaries {
		n += s.Regressions
	}
	return n
}

func name(k string) string {
	if m, ok := config.MetricByKey(k); ok {
		return m.Name
	}
	return k
}

func where(d *Delta) string {
	if d.Workers > 0 {
		return fmt.Sprintf("%d threads", d.Workers)
	}
	return units.Short(d.FileSize) + "/" + units.Short(d.RecordSize)
}

func label(r *result.Result) string {
	if r.Label != "" {
		return r.Label + " (" + r.RunID + ")"
	}
	return r.RunID
}

// Text prints the comparison for a terminal.
func (r *Report) Text(w io.Writer) {
	fmt.Fprintf(w, "Baseline: %s\nNew:      %s\n", label(r.base), label(r.cand))
	fmt.Fprintf(w, "A change counts when it is at least %.1f%% and outside the run-to-run noise band.\n", r.Threshold)
	for _, x := range r.Warnings {
		fmt.Fprintf(w, "Warning: %s\n", x)
	}
	fmt.Fprintf(w, "\n%-16s %6s %9s %8s %8s   %-22s %-22s\n", "Test", "Cells", "Geomean", "Slower", "Faster", "Worst", "Best")
	for _, s := range r.Summaries {
		worst, best := "", ""
		if s.Worst != nil {
			worst = fmt.Sprintf("%+.1f%% at %s", s.Worst.Pct, where(s.Worst))
		}
		if s.Best != nil {
			best = fmt.Sprintf("%+.1f%% at %s", s.Best.Pct, where(s.Best))
		}
		fmt.Fprintf(w, "%-16s %6d %+8.1f%% %8d %8d   %-22s %-22s\n", name(s.Metric), s.Cells, s.GeoMeanPct, s.Regressions, s.Improvements, worst, best)
	}
	var regs []*Delta
	for i := range r.Deltas {
		if d := &r.Deltas[i]; d.Significant && d.Pct < 0 {
			regs = append(regs, d)
		}
	}
	sort.Slice(regs, func(i, j int) bool { return regs[i].Pct < regs[j].Pct })
	if len(regs) > 0 {
		fmt.Fprintf(w, "\nLargest regressions:\n")
		for i, d := range regs {
			if i == 10 {
				fmt.Fprintf(w, "  ... and %d more\n", len(regs)-10)
				break
			}
			fmt.Fprintf(w, "  %-14s %-14s %s -> %s (%+.1f%%)\n", name(d.Metric), where(d), units.Rate(d.Base), units.Rate(d.Cand), d.Pct)
		}
	}
	if r.Unmatched > 0 {
		fmt.Fprintf(w, "\n%d measurements exist only in the new run and were not compared.\n", r.Unmatched)
	}
	n := r.Regressions()
	imp := 0
	for _, s := range r.Summaries {
		imp += s.Improvements
	}
	fmt.Fprintf(w, "\nResult: %d slower, %d faster beyond %.1f%%.\n", n, imp, r.Threshold)
}
