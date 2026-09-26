package report

import (
	"encoding/csv"
	"os"
	"strconv"
	"strings"

	"achilles/internal/result"
)

// WriteCSV writes one row per measurement (tidy/long format), which pivots
// cleanly in pandas, R or a spreadsheet. Throughput-mode results get one
// row per test and worker count.
func WriteCSV(path string, runs ...*result.Result) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	ff := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	i64 := func(v int64) string { return strconv.FormatInt(v, 10) }
	tp := false
	for _, r := range runs {
		if len(r.Throughput) > 0 {
			tp = true
		}
	}
	if tp {
		// One row per test, then one per worker: a cluster run is usually
		// analysed by node, and a spreadsheet can pivot on the node column.
		w.Write([]string{"run_id", "label", "test", "workers", "file_size_bytes", "record_size_bytes",
			"children_bps", "parent_bps", "min_bps", "max_bps", "avg_bps", "min_xfer_bytes",
			"parent_elapsed_ns", "cpu_util", "p50_ns", "p99_ns", "warnings"})
		for _, r := range runs {
			for _, t := range r.Throughput {
				p50, p99 := "", ""
				if t.Latency != nil {
					p50, p99 = ff(t.Latency.P50), ff(t.Latency.P99)
				}
				w.Write([]string{r.RunID, r.Label, t.Metric, strconv.Itoa(t.Workers), i64(t.FileSize), i64(t.RecordSize),
					ff(t.ChildrenBps), ff(t.ParentBps), ff(t.MinBps), ff(t.MaxBps), ff(t.AvgBps), i64(t.MinXferBytes),
					i64(t.ParentNs), ff(t.CPUUtil), p50, p99, strings.Join(t.Warnings, " | ")})
			}
		}
		if anyWorkerDetail(runs) {
			w.Write(nil)
			w.Write([]string{"run_id", "label", "test", "workers", "worker_id", "node", "file",
				"role", "bytes", "total_bytes", "ops", "elapsed_ns", "throughput_bps",
				"completion", "stonewalled", "cpu_user_ns", "cpu_sys_ns"})
			for _, r := range runs {
				for _, t := range r.Throughput {
					for _, d := range t.WorkerDetail {
						w.Write([]string{r.RunID, r.Label, t.Metric, strconv.Itoa(t.Workers),
							strconv.Itoa(d.ID), d.Node, d.File, d.Role, i64(d.Bytes), i64(d.TotalBytes),
							i64(d.Ops), i64(d.ElapsedNs), ff(d.Throughput), ff(d.Completion),
							strconv.FormatBool(d.Stonewalled), i64(d.CPUUserNs), i64(d.CPUSysNs)})
					}
				}
			}
		}
	} else {
		w.Write([]string{"run_id", "label", "test", "file_size_bytes", "record_size_bytes", "runs",
			"throughput_bps", "throughput_kBps", "throughput_stddev_bps", "throughput_cv",
			"ops_per_sec", "elapsed_ns", "cpu_util", "p50_ns", "p90_ns", "p99_ns", "p999_ns", "max_ns", "flags"})
		for _, r := range runs {
			for _, c := range r.Cells {
				row := []string{r.RunID, r.Label, c.Metric, i64(c.FileSize), i64(c.RecordSize), strconv.Itoa(c.Throughput.N),
					ff(c.Throughput.Mean), i64(int64(c.Throughput.Mean) >> 10), ff(c.Throughput.StdDev), ff(c.Throughput.CV),
					ff(c.OpsPerSec.Mean), ff(c.ElapsedNs.Mean), "", "", "", "", "", "", strings.Join(c.Flags, " ")}
				if c.CPUUtil != nil {
					row[12] = ff(c.CPUUtil.Mean)
				}
				if l := c.Latency; l != nil {
					row[13], row[14], row[15], row[16], row[17] = ff(l.P50), ff(l.P90), ff(l.P99), ff(l.P999), i64(l.MaxNs)
				}
				w.Write(row)
			}
		}
	}
	w.Flush()
	return w.Error()
}

// anyWorkerDetail reports whether a per-worker section is worth writing.
func anyWorkerDetail(runs []*result.Result) bool {
	for _, r := range runs {
		for _, t := range r.Throughput {
			if len(t.WorkerDetail) > 0 {
				return true
			}
		}
	}
	return false
}
