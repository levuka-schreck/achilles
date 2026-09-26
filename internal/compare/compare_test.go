package compare

import (
	"testing"

	"achilles/internal/config"
	"achilles/internal/result"
)

func res(runs int, vals map[[2]int64]float64, cv float64, short map[[2]int64]bool) *result.Result {
	c := config.Defaults()
	c.Runs = runs
	r := &result.Result{Config: c}
	for k, v := range vals {
		cl := result.Cell{Metric: "read", FileSize: k[0], RecordSize: k[1],
			Throughput: result.Stat{Mean: v, N: runs, CV: cv}}
		if short[k] {
			cl.Flags = []string{result.FlagShort}
		}
		r.Cells = append(r.Cells, cl)
	}
	return r
}

func TestSignificanceUsesThresholdNoiseAndShortCells(t *testing.T) {
	k1, k2, k3, k4 := [2]int64{1 << 20, 4096}, [2]int64{1 << 20, 65536}, [2]int64{4 << 20, 4096}, [2]int64{4 << 20, 65536}
	base := res(3, map[[2]int64]float64{k1: 100, k2: 100, k3: 100, k4: 100}, 0.02, nil)
	cand := res(3, map[[2]int64]float64{k1: 80, k2: 97, k3: 120, k4: 50}, 0.02, map[[2]int64]bool{k4: true})
	rep := Compare(base, cand, 5)
	got := map[[2]int64]Delta{}
	for _, d := range rep.Deltas {
		got[[2]int64{d.FileSize, d.RecordSize}] = d
	}
	if !got[k1].Significant || got[k1].Pct > -19.9 {
		t.Errorf("-20%% should be significant: %+v", got[k1])
	}
	if got[k2].Significant {
		t.Errorf("-3%% is below the threshold: %+v", got[k2])
	}
	if !got[k3].Significant || got[k3].Pct < 19.9 {
		t.Errorf("+20%% should be significant: %+v", got[k3])
	}
	if got[k4].Significant || !got[k4].Unreliable {
		t.Errorf("short cells never count: %+v", got[k4])
	}
	if rep.Regressions() != 1 {
		t.Errorf("regressions = %d, want 1", rep.Regressions())
	}
}

func TestNoiseBandSuppressesNoisyChanges(t *testing.T) {
	k := [2]int64{1 << 20, 4096}
	base := res(3, map[[2]int64]float64{k: 100}, 0.08, nil)
	cand := res(3, map[[2]int64]float64{k: 85}, 0.08, nil)
	d := Compare(base, cand, 5).Deltas[0]
	// Noise band = 2 * hypot(8%, 8%) = 22.6%, so a 15% drop is not significant.
	if d.Significant || d.NoisePct < 22 || d.NoisePct > 23 {
		t.Fatalf("%+v", d)
	}
}
