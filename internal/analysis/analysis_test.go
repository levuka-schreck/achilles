package analysis

import (
	"strings"
	"testing"

	"achilles/internal/config"
	"achilles/internal/result"
	"achilles/internal/sysinfo"
	"achilles/internal/units"
)

func synthetic() *result.Result {
	c := config.Defaults()
	c.Mode = config.ModeAuto
	c.FileSizes = []int64{256 * units.MiB, 512 * units.MiB, units.GiB, 2 * units.GiB, 4 * units.GiB}
	c.RecordSizes = []int64{64 * units.KiB, 256 * units.KiB, units.MiB}
	r := &result.Result{Config: c, Metrics: []config.Metric{config.Metrics[0]}}
	r.Host.MemAvailable, r.Host.MemTotal = 8*units.GiB, 16*units.GiB
	r.Boundaries = []sysinfo.Boundary{{Name: "dirty limit", Bytes: 1600 * units.MiB, Applies: "write"}}
	for _, fs := range c.FileSizes {
		for _, rs := range c.RecordSizes {
			v := 5e9 // memory speed below the dirty limit
			if fs >= 2*units.GiB {
				v = 1.2e9 // throttled to writeback speed
			}
			r.Cells = append(r.Cells, result.Cell{Metric: "write", FileSize: fs, RecordSize: rs,
				Throughput: result.Stat{Mean: v, N: 1}, ElapsedNs: result.Stat{Mean: 1e8}})
		}
	}
	return r
}

func TestDirtyLimitCliffIsAttributed(t *testing.T) {
	fs := Analyze(synthetic())
	found := false
	for _, f := range fs {
		if strings.Contains(f.Title, "dirty-page limit") {
			found = true
			if !strings.Contains(f.Detail, "1 GiB to 2 GiB") && !strings.Contains(f.Detail, "(1G to 2G)") {
				t.Logf("detail: %s", f.Detail)
			}
		}
	}
	if !found {
		for _, f := range fs {
			t.Logf("%s: %s", f.Severity, f.Title)
		}
		t.Fatal("dirty-limit cliff not reported")
	}
}

func TestScopeWarningWhenEverythingIsCached(t *testing.T) {
	r := synthetic()
	r.Config.FileSizes = []int64{units.MiB, 4 * units.MiB}
	fs := Analyze(r)
	if len(fs) == 0 || fs[0].Severity != "warning" || !strings.Contains(fs[0].Title, "page cache") {
		t.Fatalf("first finding should be the page-cache warning, got %+v", fs)
	}
}
