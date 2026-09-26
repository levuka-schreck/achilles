package bench

import (
	"context"
	"path/filepath"
	"testing"

	"achilles/internal/config"
	"achilles/internal/units"
)

// Every single-stream test group runs against a real file with every read
// verified, and produces a sane measurement.
func TestAllGroupsRunAndVerify(t *testing.T) {
	c := config.Defaults()
	c.SList, c.RList = []int64{2 * units.MiB}, []int64{64 * units.KiB}
	c.Extension = true
	c.Verify = true
	c.File = filepath.Join(t.TempDir(), "achilles.tmp")
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	r, err := (&Engine{Cfg: c}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, m := range c.ActiveMetrics() {
		want[m.Key] = true
	}
	for _, cl := range r.Cells {
		delete(want, cl.Metric)
		if cl.Throughput.Mean <= 0 || cl.Ops != 32 || cl.Bytes != 2*units.MiB {
			t.Errorf("%s: throughput %.0f ops %d bytes %d", cl.Metric, cl.Throughput.Mean, cl.Ops, cl.Bytes)
		}
		if cl.Error != "" {
			t.Errorf("%s: %s", cl.Metric, cl.Error)
		}
		if cl.Latency == nil || cl.Latency.Count == 0 {
			t.Errorf("%s: no latency recorded", cl.Metric)
		}
	}
	if len(want) > 0 {
		t.Errorf("metrics never measured: %v", want)
	}
}

func TestThroughputModeStonewallAccounting(t *testing.T) {
	c := config.Defaults()
	c.Threads = 3
	c.SList, c.RList = []int64{4 * units.MiB}, []int64{64 * units.KiB}
	c.Groups = []config.Group{config.GWrite, config.GRead, config.GMix}
	c.File = filepath.Join(t.TempDir(), "achilles.tmp")
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	r, err := (&Engine{Cfg: c}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Throughput) != 5 { // write, rewrite, read, reread, mix
		t.Fatalf("%d throughput tests, want 5", len(r.Throughput))
	}
	for _, tt := range r.Throughput {
		if len(tt.WorkerDetail) != 3 || tt.ChildrenBps <= 0 || tt.ParentBps <= 0 {
			t.Fatalf("%s: %+v", tt.Metric, tt)
		}
		finished := 0
		for _, w := range tt.WorkerDetail {
			if w.Bytes > w.TotalBytes || w.Completion > 1 {
				t.Errorf("%s worker %d: counted %d of %d", tt.Metric, w.ID, w.Bytes, w.TotalBytes)
			}
			if !w.Stonewalled {
				finished++
			}
		}
		if finished < 1 {
			t.Errorf("%s: no worker finished first", tt.Metric)
		}
		if tt.Metric == "write" && tt.WorkerDetail[0].TotalBytes != 4*units.MiB {
			t.Errorf("writers must complete their files: %d", tt.WorkerDetail[0].TotalBytes)
		}
	}
}
