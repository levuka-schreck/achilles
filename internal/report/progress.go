package report

import (
	"fmt"
	"io"
	"time"

	"achilles/internal/config"
	"achilles/internal/result"
	"achilles/internal/units"
)

// Progress is the --quiet event sink: one updating status line, then the
// findings. Useful when only the JSON/HTML outputs matter.
type Progress struct {
	W     io.Writer
	Cfg   *config.Config
	total int
	done  int
	began time.Time
}

func (p *Progress) Begin(r *result.Result) {
	p.began = time.Now()
	if p.Cfg.Mode == config.ModeThroughput {
		p.total = (p.Cfg.MaxThreads - p.Cfg.MinThreads + 1) * len(p.Cfg.ActiveMetrics())
	} else {
		p.total = len(p.Cfg.Cells())
	}
	fmt.Fprintf(p.W, "achilles %s: %s\n", r.Tool.Version, targetLine(r))
}

func (p *Progress) Cell(fs, rec int64, cells []*result.Cell) {
	p.done++
	fmt.Fprintf(p.W, "\r  %d/%d cells  (%s file, %s records)      ", p.done, p.total, units.Short(fs), units.Short(rec))
}

func (p *Progress) Throughput(t *result.ThroughputTest) {
	p.done++
	fmt.Fprintf(p.W, "\r  %d/%d tests  (%s, %d threads: %s)      ", p.done, p.total, t.Metric, t.Workers, units.Rate(t.ChildrenBps))
}

func (p *Progress) Warn(msg string) { fmt.Fprintf(p.W, "\nWarning: %s\n", msg) }

func (p *Progress) End(r *result.Result) {
	fmt.Fprintf(p.W, "\nFinished in %s.\n", time.Since(p.began).Round(time.Second))
	for _, f := range r.Findings {
		if f.Severity != "info" {
			fmt.Fprintf(p.W, "  [%s] %s\n", f.Severity, f.Title)
		}
	}
}
