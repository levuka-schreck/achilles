package config

import (
	"testing"

	"achilles/internal/units"
)

func auto(mod func(*Config)) *Config {
	c := Defaults()
	c.Mode = ModeAuto
	if mod != nil {
		mod(c)
	}
	return c
}

func TestDefaultAutoSweepMatchesUpstream(t *testing.T) {
	c := auto(nil)
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	cells := c.Cells()
	// 64K..16M files use 4K records up to the file size (5+6+...+13 = 81);
	// 32M..512M switch to 64K..16M records (5 sizes x 9 = 45).
	if len(cells) != 126 {
		t.Fatalf("default auto sweep has %d cells, want 126", len(cells))
	}
	for _, cl := range cells {
		if cl.FileSize > Crossover && cl.RecSize < LargeRec {
			t.Fatalf("crossover not applied: %+v", cl)
		}
		if cl.RecSize > cl.FileSize {
			t.Fatalf("record larger than file: %+v", cl)
		}
	}
}

func TestBoundedSweepMatchesCBinaryOutput(t *testing.T) {
	// iozone -a -n 64k -g 4m -q 1m produced these rows on the reference build.
	c := auto(func(c *Config) {
		c.MinFile, c.MaxFile, c.MaxRec, c.SetMaxRec = 64*units.KiB, 4*units.MiB, units.MiB, true
	})
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	want := map[int64]int{64: 5, 128: 6, 256: 7, 512: 8, 1024: 9, 2048: 9, 4096: 9}
	got := map[int64]int{}
	for _, cl := range c.Cells() {
		got[cl.FileSize/1024]++
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("file %dK: %d records, want %d", k, got[k], v)
		}
	}
}

func TestNoCrossoverAndExplicitLists(t *testing.T) {
	c := auto(func(c *Config) { c.NoCrossover = true })
	c.Finalize()
	for _, cl := range c.Cells() {
		if cl.FileSize == 512*units.MiB && cl.RecSize == 4*units.KiB {
			return
		}
	}
	t.Fatal("-z should keep 4K records on 512M files")
}

func TestMultipleSizesImplyAuto(t *testing.T) {
	c := Defaults()
	c.SList = []int64{units.MiB, 4 * units.MiB}
	c.RList = []int64{4 * units.KiB, 64 * units.KiB}
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	if c.Mode != ModeAuto || len(c.Cells()) != 4 {
		t.Fatalf("mode %s, %d cells; want auto with 4", c.Mode, len(c.Cells()))
	}
}

func TestThroughputRejectsAutoFlags(t *testing.T) {
	c := auto(func(c *Config) { c.Threads = 2 })
	if err := c.Finalize(); err == nil {
		t.Fatal("expected an error mixing -a and -t")
	}
}

func TestTestNumbersValidatedAndOrdered(t *testing.T) {
	c := Defaults()
	c.Groups = []Group{GRandom, GWrite, GRandom}
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	if len(c.Groups) != 2 || c.Groups[0] != GWrite {
		t.Fatalf("groups %v", c.Groups)
	}
	c = Defaults()
	c.Groups = []Group{13}
	if err := c.Finalize(); err == nil {
		t.Fatal("-i 13 should be rejected")
	}
}

// Throughput mode sweeps sizes as well as worker counts: that grid is what
// makes a surface out of a concurrency run.
func TestThroughputSweepGrid(t *testing.T) {
	c := Defaults()
	c.SList = []int64{4 << 20, 1 << 20} // deliberately out of order
	c.RList = []int64{256 << 10, 64 << 10, 64 << 10}
	c.MinThreads, c.MaxThreads, c.Threads = 1, 3, 1
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	if c.Mode != ModeThroughput {
		t.Fatalf("mode %v: several -s/-r with -t must stay throughput, not become auto", c.Mode)
	}
	if got := c.FileSizes; len(got) != 2 || got[0] != 1<<20 || got[1] != 4<<20 {
		t.Errorf("file sizes %v: want sorted and deduplicated", got)
	}
	if got := c.RecordSizes; len(got) != 2 || got[0] != 64<<10 || got[1] != 256<<10 {
		t.Errorf("record sizes %v: want sorted and deduplicated", got)
	}
	pts := c.ThroughputPoints()
	if len(pts) != 3*2*2 {
		t.Fatalf("%d points, want 12", len(pts))
	}
	// Workers outermost keeps each scaling curve contiguous in the output.
	if pts[0].Workers != 1 || pts[len(pts)-1].Workers != 3 {
		t.Errorf("worker count should vary slowest: %+v .. %+v", pts[0], pts[len(pts)-1])
	}
	seen := map[ThroughputPoint]bool{}
	for _, p := range pts {
		if seen[p] {
			t.Errorf("duplicate grid point %+v", p)
		}
		seen[p] = true
		if p.RecordSize > p.FileSize {
			t.Errorf("point %+v has records larger than the file", p)
		}
	}
}

// A record larger than the smallest file has no crossover rule to save it
// in throughput mode, so it must be rejected rather than silently skipped.
func TestThroughputSweepRejectsOversizedRecord(t *testing.T) {
	c := Defaults()
	c.SList = []int64{1 << 20}
	c.RList = []int64{4 << 20}
	c.MinThreads, c.MaxThreads, c.Threads = 1, 1, 1
	if err := c.Finalize(); err == nil {
		t.Error("a record larger than every file size should be rejected")
	}
}

// A single-stream run with several sizes still means auto mode.
func TestSeveralSizesWithoutThreadsIsAutoMode(t *testing.T) {
	c := Defaults()
	c.SList = []int64{1 << 20, 4 << 20}
	c.RList = []int64{64 << 10}
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	if c.Mode != ModeAuto {
		t.Errorf("mode %v, want auto", c.Mode)
	}
}
