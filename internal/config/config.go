// Package config holds the effective run configuration, the registry of
// iozone tests and metrics, and the auto-mode sweep rules.
package config

import (
	"fmt"
	"sort"
	"time"

	"achilles/internal/datagen"
	"achilles/internal/units"
)

// Group is an iozone test number as selected with -i.
type Group int

const (
	GWrite      Group = 0  // write / rewrite
	GRead       Group = 1  // read / re-read
	GRandom     Group = 2  // random read / random write
	GBackward   Group = 3  // backward read
	GRecRewrite Group = 4  // record rewrite
	GStride     Group = 5  // stride read
	GFwrite     Group = 6  // fwrite / re-fwrite
	GFread      Group = 7  // fread / re-fread
	GMix        Group = 8  // random mix (throughput mode only)
	GPwrite     Group = 9  // pwrite / re-pwrite
	GPread      Group = 10 // pread / re-pread
	GPwritev    Group = 11 // pwritev / re-pwritev
	GPreadv     Group = 12 // preadv / re-preadv
	NumGroups         = 13
)

// GroupNames describes -i values for help and validation.
var GroupNames = [NumGroups]string{
	"write/rewrite", "read/re-read", "random-read/write", "read-backwards",
	"re-write-record", "stride-read", "fwrite/re-fwrite", "fread/re-fread",
	"random-mix", "pwrite/re-pwrite", "pread/re-pread", "pwritev/re-pwritev", "preadv/re-preadv",
}

// Metric is one reported column: a group produces one or two metrics.
type Metric struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Group  Group  `json:"group"`
	Kind   string `json:"kind"` // "read", "write" or "mixed"
	Retest bool   `json:"retest,omitempty"`
	// Classic presentation.
	ColTop, ColBottom string `json:"-"`
	Excel             string `json:"-"` // -R section title
	TPName            string `json:"-"` // throughput-mode label ("initial writers")
	TPExcel           string `json:"-"`
}

// Metrics in classic column order.
var Metrics = []Metric{
	{Key: "write", Name: "Write", Group: GWrite, Kind: "write", ColBottom: "write", Excel: "Writer report", TPName: "initial writers", TPExcel: "Initial write"},
	{Key: "rewrite", Name: "Rewrite", Group: GWrite, Kind: "write", Retest: true, ColBottom: "rewrite", Excel: "Re-writer report", TPName: "rewriters", TPExcel: "Rewrite"},
	{Key: "read", Name: "Read", Group: GRead, Kind: "read", ColBottom: "read", Excel: "Reader report", TPName: "readers", TPExcel: "Read"},
	{Key: "reread", Name: "Re-read", Group: GRead, Kind: "read", Retest: true, ColBottom: "reread", Excel: "Re-Reader report", TPName: "re-readers", TPExcel: "Re-read"},
	{Key: "randread", Name: "Random read", Group: GRandom, Kind: "read", ColTop: "random", ColBottom: "read", Excel: "Random read report", TPName: "random readers", TPExcel: "Random read"},
	{Key: "randwrite", Name: "Random write", Group: GRandom, Kind: "write", ColTop: "random", ColBottom: "write", Excel: "Random write report", TPName: "random writers", TPExcel: "Random write"},
	{Key: "bkwdread", Name: "Backward read", Group: GBackward, Kind: "read", ColTop: "bkwd", ColBottom: "read", Excel: "Backward read report", TPName: "reverse readers", TPExcel: "Reverse Read"},
	{Key: "recrewrite", Name: "Record rewrite", Group: GRecRewrite, Kind: "write", ColTop: "record", ColBottom: "rewrite", Excel: "Record rewrite report"},
	{Key: "strideread", Name: "Stride read", Group: GStride, Kind: "read", ColTop: "stride", ColBottom: "read", Excel: "Stride read report", TPName: "stride readers", TPExcel: "Stride read"},
	{Key: "fwrite", Name: "Fwrite", Group: GFwrite, Kind: "write", ColBottom: "fwrite", Excel: "Fwrite report"},
	{Key: "frewrite", Name: "Re-fwrite", Group: GFwrite, Kind: "write", Retest: true, ColBottom: "frewrite", Excel: "Re-Fwrite report"},
	{Key: "fread", Name: "Fread", Group: GFread, Kind: "read", ColBottom: "fread", Excel: "Fread report"},
	{Key: "freread", Name: "Re-fread", Group: GFread, Kind: "read", Retest: true, ColBottom: "freread", Excel: "Re-Fread report"},
	{Key: "mix", Name: "Mixed workload", Group: GMix, Kind: "mixed", TPName: "mixed workload", TPExcel: "Mixed workload"},
	{Key: "pwrite", Name: "Pwrite", Group: GPwrite, Kind: "write", ColBottom: "pwrite", Excel: "Pwrite report", TPName: "pwrite writers", TPExcel: "Pwrite"},
	{Key: "repwrite", Name: "Re-pwrite", Group: GPwrite, Kind: "write", Retest: true, ColBottom: "repwrite", Excel: "Re-Pwrite report"},
	{Key: "pread", Name: "Pread", Group: GPread, Kind: "read", ColBottom: "pread", Excel: "Pread report", TPName: "pread readers", TPExcel: "Pread"},
	{Key: "repread", Name: "Re-pread", Group: GPread, Kind: "read", Retest: true, ColBottom: "repread", Excel: "Re-Pread report"},
	{Key: "pwritev", Name: "Pwritev", Group: GPwritev, Kind: "write", ColBottom: "pwritev", Excel: "Pwritev report"},
	{Key: "repwritev", Name: "Re-pwritev", Group: GPwritev, Kind: "write", Retest: true, ColBottom: "repwritev", Excel: "Re-Pwritev report"},
	{Key: "preadv", Name: "Preadv", Group: GPreadv, Kind: "read", ColBottom: "preadv", Excel: "Preadv report"},
	{Key: "repreadv", Name: "Re-preadv", Group: GPreadv, Kind: "read", Retest: true, ColBottom: "repreadv", Excel: "Re-Preadv report"},
}

// MetricByKey finds a metric.
func MetricByKey(k string) (Metric, bool) {
	for _, m := range Metrics {
		if m.Key == k {
			return m, true
		}
	}
	return Metric{}, false
}

// ThroughputOrder is the sequence iozone's throughput mode runs tests in.
var ThroughputOrder = []string{"write", "rewrite", "read", "reread", "bkwdread", "strideread",
	"randread", "mix", "randwrite", "pwrite", "pread"}

// Iozone defaults.
const (
	DefaultFileSize   = 512 * units.KiB
	DefaultRecordSize = 4 * units.KiB
	AutoMinFile       = 64 * units.KiB
	AutoMaxFile       = 512 * units.MiB
	AutoMinRec        = 4 * units.KiB
	AutoMaxRec        = 16 * units.MiB
	Crossover         = 16 * units.MiB // above this file size auto mode skips small records
	LargeRec          = 64 * units.KiB // ... starting from this record size
	DefaultStride     = 17
	MinRecord         = 128
	MaxRecord         = 1 * units.GiB // iozone capped at 16 MiB; we only warn above that
)

// Mode is what kind of run this is.
type Mode string

const (
	ModeSingle     Mode = "single"
	ModeAuto       Mode = "auto"
	ModeThroughput Mode = "throughput"
)

// Config is the effective configuration of a run.
type Config struct {
	Mode Mode `json:"mode"`

	// Sweep definition (iozone -a/-s/-r/-n/-g/-y/-q/-z/-+x).
	SList       []int64 `json:"-"`
	RList       []int64 `json:"-"`
	MinFile     int64   `json:"-"`
	MaxFile     int64   `json:"-"`
	MinRec      int64   `json:"-"`
	MaxRec      int64   `json:"-"`
	SetMinRec   bool    `json:"-"`
	SetMaxRec   bool    `json:"-"`
	NoCrossover bool    `json:"no_crossover,omitempty"`
	Multiplier  int64   `json:"multiplier"`
	RWOnly      bool    `json:"-"` // -A

	FileSizes   []int64 `json:"file_sizes"`
	RecordSizes []int64 `json:"record_sizes"`

	Groups    []Group `json:"groups"`
	Extension bool    `json:"extension_tests,omitempty"` // -E
	NoRetest  bool    `json:"no_retest,omitempty"`       // -+n

	// I/O semantics.
	Direct       bool          `json:"direct,omitempty"`        // -I
	OSync        bool          `json:"o_sync,omitempty"`        // -o
	ODSync       bool          `json:"o_dsync,omitempty"`       // -+D
	ORSync       bool          `json:"o_rsync,omitempty"`       // -+r
	IncludeFsync bool          `json:"include_fsync,omitempty"` // -e
	IncludeClose bool          `json:"include_close,omitempty"` // -c
	Mmap         bool          `json:"mmap,omitempty"`          // -B
	Msync        string        `json:"msync,omitempty"`         // -D async / -G sync
	Madvise      int           `json:"madvise,omitempty"`       // -+A (1-based; 0 = off)
	Stride       int64         `json:"stride_records"`          // -j
	Purge        bool          `json:"purge_cpu_cache,omitempty"`
	CacheSize    int64         `json:"cpu_cache_size"`          // -S, used by -p
	CacheLine    int64         `json:"cpu_cache_line_size"`     // -L
	Fetch        bool          `json:"-"`                       // prime buffers before timing
	Compute      time.Duration `json:"compute_delay,omitempty"` // -J
	Jitter       bool          `json:"jitter,omitempty"`        // -K
	FileLock     bool          `json:"file_lock,omitempty"`     // -W
	NoTruncate   bool          `json:"no_truncate,omitempty"`

	// Files.
	File      string   `json:"file"`            // -f
	Files     []string `json:"files,omitempty"` // -F
	KeepFiles bool     `json:"keep_files,omitempty"`

	// Throughput mode.
	Threads           int           `json:"threads,omitempty"`
	MinThreads        int           `json:"min_threads,omitempty"`
	MaxThreads        int           `json:"max_threads,omitempty"`
	Stonewall         bool          `json:"stonewall"`
	StartDelay        time.Duration `json:"start_delay,omitempty"`
	MixReadPct        int           `json:"mix_read_pct,omitempty"`
	SeqMix            bool          `json:"sequential_mix,omitempty"`
	ConstantAggregate bool          `json:"constant_aggregate,omitempty"`
	ShowChildBytes    bool          `json:"-"`
	PinCPU            int           `json:"pin_cpu"` // -P, -1 = off

	// Output.
	Units         string `json:"units"` // "kB", "ops", "usop"
	CPUUtil       bool   `json:"cpu_util,omitempty"`
	ExcelText     bool   `json:"-"`
	XLSXPath      string `json:"-"`
	ShowUname     bool   `json:"-"`
	Quiet         bool   `json:"-"`
	TraceDir      string `json:"-"`
	OffsetLatency bool   `json:"-"` // -Q: classic wol/rwol/rol/rrol.dat files

	// Methodology.
	Pattern     datagen.Spec  `json:"-"`
	Pool        int64         `json:"pattern_period"` // repeat distance of random data
	PatternName string        `json:"pattern"`
	Verify      bool          `json:"verify,omitempty"`
	Runs        int           `json:"runs"`
	Evict       bool          `json:"evict_between_tests,omitempty"`
	DropCaches  bool          `json:"drop_caches_between_tests,omitempty"`
	Latency     bool          `json:"latency"`
	Histograms  bool          `json:"histograms,omitempty"`
	MinReliable time.Duration `json:"min_reliable_duration"`
	Rest        time.Duration `json:"rest_between_tests,omitempty"` // -+q
	Seed        uint64        `json:"seed"`                         // access-order seed (iozone used a fixed one)
	SeedSet     bool          `json:"-"`                            // --seed given: data content is reproducible too
	DataSeed    uint64        `json:"-"`                            // per-run random unless --seed

	// Cluster mode (-+m). All master-side: agents are configured over the
	// wire, not from a command line.
	ClusterFile     string        `json:"cluster_file,omitempty"`
	ClusterPort     int           `json:"cluster_port,omitempty"`
	ClusterHost     string        `json:"cluster_host,omitempty"` // how agents reach the master
	ClusterBind     string        `json:"-"`
	ClusterNoLaunch bool          `json:"cluster_no_launch,omitempty"`
	ClusterTimeout  time.Duration `json:"-"`
	Launcher        string        `json:"cluster_launcher,omitempty"` // remote shell, default ssh

	JSONPath, HTMLPath, CSVPath string   `json:"-"`
	Label                       string   `json:"label,omitempty"`
	CommandLine                 string   `json:"command_line"`
	Warnings                    []string `json:"-"`
}

// Defaults returns iozone's defaults plus achilles's own methodology defaults.
func Defaults() *Config {
	return &Config{
		Mode:        ModeSingle,
		Multiplier:  2,
		MinFile:     AutoMinFile,
		MaxFile:     AutoMaxFile,
		MinRec:      AutoMinRec,
		MaxRec:      AutoMaxRec,
		Stride:      DefaultStride,
		CacheSize:   1 * units.MiB,
		CacheLine:   32,
		Fetch:       true,
		File:        "achilles.tmp",
		Stonewall:   true,
		PinCPU:      -1,
		Units:       "kB",
		Pattern:     datagen.Spec{Kind: datagen.Random},
		Pool:        datagen.DefaultCellPeriod,
		Runs:        1,
		Latency:     true,
		MinReliable: 100 * time.Microsecond,
	}
}

// Cell is one (file size, record size) point of a sweep.
type Cell struct {
	FileSize int64
	RecSize  int64
}

// Finalize validates the configuration and derives sizes and test groups.
func (c *Config) Finalize() error {
	if c.Multiplier < 2 {
		c.Multiplier = 2
	}
	// Throughput mode can sweep sizes too: several -s and -r values give a
	// workers x file size x record size grid, which is what makes a surface
	// out of a concurrency run. Only a single-stream run turns into auto
	// mode, where several sizes have always meant "sweep these".
	wantThroughput := c.Threads > 0 || c.MinThreads > 0 || c.MaxThreads > 0 || c.ClusterFile != ""
	if (len(c.SList) > 1 || len(c.RList) > 1) && !wantThroughput {
		if c.Mode == ModeSingle {
			c.Mode = ModeAuto
		}
		c.NoCrossover = true
	}
	if c.ClusterFile != "" {
		// A cluster runs throughput tests: every node's workers hit the
		// storage at once. Without -t the worker count comes from the
		// cluster file, which is what -+m alone meant in iozone.
		if c.Mode == ModeAuto {
			return fmt.Errorf("cluster mode (-+m) runs throughput tests; it cannot be combined with auto-mode flags (-a/-A/-n/-g/-y/-q). Several -s and -r values are fine: they sweep a grid.")
		}
		c.Mode = ModeThroughput
		if c.Units == "usop" {
			return fmt.Errorf("microseconds-per-operation mode (-N) is not supported in cluster mode")
		}
	}
	if c.Threads > 0 || c.MinThreads > 0 || c.MaxThreads > 0 {
		if c.Mode == ModeAuto {
			return fmt.Errorf("throughput mode (-t/-l/-u) cannot be combined with auto-mode flags (-a/-A/-n/-g/-y/-q)")
		}
		c.Mode = ModeThroughput
		switch {
		case c.MinThreads == 0 && c.MaxThreads == 0:
			c.MinThreads, c.MaxThreads = c.Threads, c.Threads
		case c.MinThreads == 0:
			c.MinThreads = 1
		case c.MaxThreads == 0:
			c.MaxThreads = c.MinThreads
		}
		if c.Threads == 0 {
			c.Threads = c.MinThreads
		}
		if c.MaxThreads < c.MinThreads {
			return fmt.Errorf("-u %d is below -l %d", c.MaxThreads, c.MinThreads)
		}
		if c.MaxThreads > 4096 {
			return fmt.Errorf("at most 4096 workers are supported")
		}
		if c.Units == "usop" {
			return fmt.Errorf("microseconds-per-operation mode (-N) is not supported in throughput mode")
		}
	}
	if c.Runs < 1 {
		c.Runs = 1
	}
	if c.Stride < 1 {
		c.Stride = 1
	}

	// Test groups.
	if len(c.Groups) == 0 {
		switch {
		case c.RWOnly:
			c.Groups = []Group{GWrite, GRead}
		case c.Mode == ModeThroughput:
			c.Groups = []Group{GWrite, GRead, GBackward, GStride, GRandom, GMix}
			if c.Extension {
				c.Groups = append(c.Groups, GPwrite, GPread)
			}
		default:
			c.Groups = []Group{GWrite, GRead, GRandom, GBackward, GRecRewrite, GStride, GFwrite, GFread}
			if c.Extension {
				c.Groups = append(c.Groups, GPwrite, GPread, GPwritev, GPreadv)
			}
		}
	}
	seen := map[Group]bool{}
	var gs []Group
	for _, g := range c.Groups {
		if g < 0 || g >= NumGroups {
			return fmt.Errorf("-i %d: no such test (0-%d)", g, NumGroups-1)
		}
		if !seen[g] {
			seen[g] = true
			gs = append(gs, g)
		}
	}
	// Tests always run in iozone order; writers create the file readers use.
	sortGroups(gs)
	c.Groups = gs
	if c.Mode != ModeThroughput && seen[GMix] {
		c.Warnings = append(c.Warnings, "test 8 (random mix) only runs in throughput mode (-t); it is skipped here, as in iozone")
	}
	if c.Mode == ModeThroughput {
		for _, g := range []Group{GRecRewrite, GFwrite, GFread, GPwritev, GPreadv} {
			if seen[g] {
				c.Warnings = append(c.Warnings, fmt.Sprintf("test %d (%s) has no throughput-mode variant in iozone; skipped", g, GroupNames[g]))
			}
		}
	}

	// Sizes.
	switch c.Mode {
	case ModeAuto:
		c.FileSizes, c.RecordSizes = c.autoAxes()
	case ModeThroughput:
		c.FileSizes, c.RecordSizes = []int64{DefaultFileSize}, []int64{DefaultRecordSize}
		if len(c.SList) > 0 {
			c.FileSizes = sortedUnique(c.SList)
		}
		if len(c.RList) > 0 {
			c.RecordSizes = sortedUnique(c.RList)
		}
	default:
		fs := int64(DefaultFileSize)
		if len(c.SList) > 0 {
			fs = c.SList[0]
		}
		rs := int64(DefaultRecordSize)
		if len(c.RList) > 0 {
			rs = c.RList[0]
		}
		c.FileSizes, c.RecordSizes = []int64{fs}, []int64{rs}
	}
	for _, r := range c.RecordSizes {
		if r < MinRecord {
			return fmt.Errorf("record size %d bytes is below the minimum of %d", r, MinRecord)
		}
		if r > MaxRecord {
			return fmt.Errorf("record size %s exceeds the %s maximum", units.Human(r), units.Human(MaxRecord))
		}
	}
	if c.Mode == ModeAuto && len(c.Cells()) == 0 {
		return fmt.Errorf("the sweep is empty: every record size exceeds every file size")
	}
	if c.Mode == ModeThroughput {
		// Every combination runs, so the smallest file must hold the
		// largest record; there is no crossover rule to fall back on.
		if r, f := c.RecordSizes[len(c.RecordSizes)-1], c.FileSizes[0]; r > f {
			return fmt.Errorf("record size %s is larger than the file size %s; in throughput mode every -r runs against every -s",
				units.Human(r), units.Human(f))
		}
	} else if c.Mode != ModeAuto && c.RecordSizes[0] > c.FileSizes[0] {
		return fmt.Errorf("record size %s is larger than the file size %s", units.Human(c.RecordSizes[0]), units.Human(c.FileSizes[0]))
	}
	c.PatternName = c.Pattern.String()
	if c.Verify && c.Mode == ModeThroughput && c.Pattern.Kind != datagen.Random {
		// fine, just slower
	}
	return nil
}

func sortGroups(gs []Group) {
	for i := 1; i < len(gs); i++ {
		for j := i; j > 0 && gs[j] < gs[j-1]; j-- {
			gs[j], gs[j-1] = gs[j-1], gs[j]
		}
	}
}

func (c *Config) autoAxes() (files, recs []int64) {
	if len(c.SList) > 1 {
		files = append(files, c.SList...)
	} else {
		lo, hi := c.MinFile, c.MaxFile
		if len(c.SList) == 1 {
			lo, hi = c.SList[0], c.SList[0]
		}
		for s := lo; s <= hi; s *= c.Multiplier {
			files = append(files, s)
		}
	}
	recs = c.recordAxis(c.MinRec)
	return files, recs
}

func (c *Config) recordAxis(lo int64) []int64 {
	if len(c.RList) > 1 {
		return append([]int64(nil), c.RList...)
	}
	hi := c.MaxRec
	if len(c.RList) == 1 {
		lo, hi = c.RList[0], c.RList[0]
	}
	var recs []int64
	for r := lo; r <= hi; r *= c.Multiplier {
		recs = append(recs, r)
	}
	return recs
}

// crossover reports whether auto mode's small-record skipping applies:
// only when no explicit -s/-r/-y/-q was given and -z is off (iozone rules).
func (c *Config) crossover() bool {
	return c.Mode == ModeAuto && !c.NoCrossover && len(c.SList) == 0 && len(c.RList) == 0 && !c.SetMinRec && !c.SetMaxRec
}

// Cells enumerates the sweep in execution order.
func (c *Config) Cells() []Cell {
	var out []Cell
	large := false
	for _, fs := range c.FileSizes {
		recs := c.RecordSizes
		if c.crossover() && fs > Crossover {
			large = true
		}
		if large {
			recs = c.recordAxis(LargeRec)
		}
		for _, r := range recs {
			if r > fs {
				break
			}
			out = append(out, Cell{FileSize: fs, RecSize: r})
		}
	}
	return out
}

// ActiveMetrics lists metrics produced by the selected groups, in column order.
func (c *Config) ActiveMetrics() []Metric {
	sel := map[Group]bool{}
	for _, g := range c.Groups {
		sel[g] = true
	}
	var out []Metric
	for _, m := range Metrics {
		if !sel[m.Group] {
			continue
		}
		if c.Mode == ModeThroughput {
			if m.TPName == "" {
				continue
			}
		} else if m.Group == GMix {
			continue
		}
		if c.NoRetest && m.Retest && m.Group != GRandom {
			continue
		}
		out = append(out, m)
	}
	return out
}

// ColumnMetrics lists every metric the classic single-stream table shows:
// iozone prints blank columns for unselected tests, so layouts line up.
func (c *Config) ColumnMetrics() []Metric {
	var out []Metric
	for _, m := range Metrics {
		if m.Group == GMix {
			continue
		}
		if m.Group >= GPwrite && !c.Extension && !c.hasGroup(m.Group) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (c *Config) hasGroup(g Group) bool {
	for _, x := range c.Groups {
		if x == g {
			return true
		}
	}
	return false
}

// sortedUnique returns v ascending with duplicates removed, leaving v alone.
func sortedUnique(v []int64) []int64 {
	out := append([]int64(nil), v...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	n := 0
	for i, x := range out {
		if i == 0 || x != out[n-1] {
			out[n] = x
			n++
		}
	}
	return out[:n]
}

// ThroughputPoints is every (workers, file size, record size) a throughput
// run measures, in the order it runs them: workers outermost so a scaling
// curve is contiguous, then file size, then record size.
func (c *Config) ThroughputPoints() []ThroughputPoint {
	var out []ThroughputPoint
	for n := c.MinThreads; n <= c.MaxThreads; n++ {
		for _, fs := range c.FileSizes {
			for _, rec := range c.RecordSizes {
				if rec > fs {
					continue // no records would fit
				}
				out = append(out, ThroughputPoint{Workers: n, FileSize: fs, RecordSize: rec})
			}
		}
	}
	return out
}

// ThroughputPoint is one cell of a throughput run's grid.
type ThroughputPoint struct {
	Workers              int
	FileSize, RecordSize int64
}
