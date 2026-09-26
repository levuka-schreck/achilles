package config

import (
	"encoding/json"
	"fmt"
	"time"

	"achilles/internal/datagen"
)

// Portable is the part of a Config that decides what a worker actually does,
// in a form that survives a trip over the wire to another machine. Cluster
// agents are configured with this, so every node runs the same test.
//
// Fields that only concern the master -- output paths, sweep inputs, report
// formatting -- are deliberately absent. TestPortableCoversConfig fails if a
// new Config field is added without being classified here or in masterOnly,
// so this cannot silently drift.
type Portable struct {
	Mode        Mode    `json:"mode"`
	FileSizes   []int64 `json:"file_sizes"`
	RecordSizes []int64 `json:"record_sizes"`
	Groups      []Group `json:"groups"`
	Extension   bool    `json:"extension_tests"`
	NoRetest    bool    `json:"no_retest"`

	Direct       bool          `json:"direct"`
	OSync        bool          `json:"o_sync"`
	ODSync       bool          `json:"o_dsync"`
	ORSync       bool          `json:"o_rsync"`
	IncludeFsync bool          `json:"include_fsync"`
	IncludeClose bool          `json:"include_close"`
	Mmap         bool          `json:"mmap"`
	Msync        string        `json:"msync"`
	Madvise      int           `json:"madvise"`
	Stride       int64         `json:"stride_records"`
	Purge        bool          `json:"purge_cpu_cache"`
	CacheSize    int64         `json:"cpu_cache_size"`
	CacheLine    int64         `json:"cpu_cache_line_size"`
	Fetch        bool          `json:"fetch"`
	Compute      time.Duration `json:"compute_delay"`
	Jitter       bool          `json:"jitter"`
	FileLock     bool          `json:"file_lock"`
	NoTruncate   bool          `json:"no_truncate"`

	File      string   `json:"file"`
	Files     []string `json:"files"`
	KeepFiles bool     `json:"keep_files"`

	MinThreads        int           `json:"min_threads"`
	MaxThreads        int           `json:"max_threads"`
	Threads           int           `json:"threads"`
	Stonewall         bool          `json:"stonewall"`
	StartDelay        time.Duration `json:"start_delay"`
	MixReadPct        int           `json:"mix_read_pct"`
	SeqMix            bool          `json:"sequential_mix"`
	ConstantAggregate bool          `json:"constant_aggregate"`
	PinCPU            int           `json:"pin_cpu"`

	Units       string        `json:"units"`
	CPUUtil     bool          `json:"cpu_util"`
	PatternName string        `json:"pattern"`
	Pool        int64         `json:"pattern_period"`
	Verify      bool          `json:"verify"`
	Evict       bool          `json:"evict_between_tests"`
	DropCaches  bool          `json:"drop_caches_between_tests"`
	Latency     bool          `json:"latency"`
	Histograms  bool          `json:"histograms"`
	MinReliable time.Duration `json:"min_reliable_duration"`
	Rest        time.Duration `json:"rest_between_tests"`
	Seed        uint64        `json:"seed"`
	SeedSet     bool          `json:"seed_set"`
	DataSeed    uint64        `json:"data_seed"`
	Label       string        `json:"label"`
	CommandLine string        `json:"command_line"`
}

// masterOnly lists Config fields that are not sent to agents, with the
// reason. Keeping the reasons here makes the classification reviewable.
var masterOnly = map[string]string{
	"SList": "sweep input, already resolved into FileSizes", "RList": "sweep input, already resolved into RecordSizes",
	"MinFile": "sweep input", "MaxFile": "sweep input", "MinRec": "sweep input", "MaxRec": "sweep input",
	"SetMinRec": "sweep input", "SetMaxRec": "sweep input", "NoCrossover": "sweep input",
	"Multiplier": "sweep input", "RWOnly": "sweep input",
	"Pattern":   "reconstructed on the agent from PatternName",
	"ExcelText": "report formatting", "XLSXPath": "master writes reports",
	"ShowUname": "report formatting", "Quiet": "master controls its own output",
	"ShowChildBytes": "report formatting", "OffsetLatency": "master-side .dat files",
	"TraceDir": "master-side trace files", "JSONPath": "master writes reports",
	"HTMLPath": "master writes reports", "CSVPath": "master writes reports",
	"Warnings": "master's own warnings", "Runs": "master repeats the whole run",
	// Cluster topology and launching are the master's business; an agent is
	// told what to run, never how the cluster is wired together.
	"ClusterFile": "the master owns the cluster topology", "ClusterPort": "master-side listener",
	"ClusterHost": "master-side listener", "ClusterBind": "master-side listener",
	"ClusterNoLaunch": "master-side launch policy", "ClusterTimeout": "master-side timeout",
	"Launcher": "master-side launch policy",
}

// ToPortable extracts the transportable part of c.
func (c *Config) ToPortable() Portable {
	return Portable{
		Mode: c.Mode, FileSizes: c.FileSizes, RecordSizes: c.RecordSizes, Groups: c.Groups,
		Extension: c.Extension, NoRetest: c.NoRetest,
		Direct: c.Direct, OSync: c.OSync, ODSync: c.ODSync, ORSync: c.ORSync,
		IncludeFsync: c.IncludeFsync, IncludeClose: c.IncludeClose, Mmap: c.Mmap, Msync: c.Msync,
		Madvise: c.Madvise, Stride: c.Stride, Purge: c.Purge, CacheSize: c.CacheSize,
		CacheLine: c.CacheLine, Fetch: c.Fetch, Compute: c.Compute, Jitter: c.Jitter,
		FileLock: c.FileLock, NoTruncate: c.NoTruncate,
		File: c.File, Files: c.Files, KeepFiles: c.KeepFiles,
		MinThreads: c.MinThreads, MaxThreads: c.MaxThreads, Threads: c.Threads,
		Stonewall: c.Stonewall, StartDelay: c.StartDelay, MixReadPct: c.MixReadPct,
		SeqMix: c.SeqMix, ConstantAggregate: c.ConstantAggregate, PinCPU: c.PinCPU,
		Units: c.Units, CPUUtil: c.CPUUtil, PatternName: c.PatternName, Pool: c.Pool,
		Verify: c.Verify, Evict: c.Evict, DropCaches: c.DropCaches, Latency: c.Latency,
		Histograms: c.Histograms, MinReliable: c.MinReliable, Rest: c.Rest,
		Seed: c.Seed, SeedSet: c.SeedSet, DataSeed: c.DataSeed,
		Label: c.Label, CommandLine: c.CommandLine,
	}
}

// FromPortable rebuilds a runnable Config on an agent. It starts from
// Defaults so any master-only field keeps a sane value rather than a zero.
func FromPortable(p Portable) (*Config, error) {
	c := Defaults()
	c.Mode, c.FileSizes, c.RecordSizes, c.Groups = p.Mode, p.FileSizes, p.RecordSizes, p.Groups
	c.Extension, c.NoRetest = p.Extension, p.NoRetest
	c.Direct, c.OSync, c.ODSync, c.ORSync = p.Direct, p.OSync, p.ODSync, p.ORSync
	c.IncludeFsync, c.IncludeClose, c.Mmap, c.Msync = p.IncludeFsync, p.IncludeClose, p.Mmap, p.Msync
	c.Madvise, c.Stride, c.Purge, c.CacheSize = p.Madvise, p.Stride, p.Purge, p.CacheSize
	c.CacheLine, c.Fetch, c.Compute, c.Jitter = p.CacheLine, p.Fetch, p.Compute, p.Jitter
	c.FileLock, c.NoTruncate = p.FileLock, p.NoTruncate
	c.File, c.Files, c.KeepFiles = p.File, p.Files, p.KeepFiles
	c.MinThreads, c.MaxThreads, c.Threads = p.MinThreads, p.MaxThreads, p.Threads
	c.Stonewall, c.StartDelay, c.MixReadPct = p.Stonewall, p.StartDelay, p.MixReadPct
	c.SeqMix, c.ConstantAggregate, c.PinCPU = p.SeqMix, p.ConstantAggregate, p.PinCPU
	c.Units, c.CPUUtil, c.PatternName, c.Pool = p.Units, p.CPUUtil, p.PatternName, p.Pool
	c.Verify, c.Evict, c.DropCaches = p.Verify, p.Evict, p.DropCaches
	c.Latency, c.Histograms, c.MinReliable, c.Rest = p.Latency, p.Histograms, p.MinReliable, p.Rest
	c.Seed, c.SeedSet, c.DataSeed = p.Seed, p.SeedSet, p.DataSeed
	c.Label, c.CommandLine = p.Label, p.CommandLine
	spec, err := datagen.ParseSpec(p.PatternName)
	if err != nil {
		return nil, fmt.Errorf("pattern %q from master: %w", p.PatternName, err)
	}
	c.Pattern = spec
	if len(c.FileSizes) == 0 || len(c.RecordSizes) == 0 {
		return nil, fmt.Errorf("master sent no file or record sizes")
	}
	if c.Pool <= 0 {
		c.Pool = datagen.DefaultCellPeriod
	}
	return c, nil
}

// MarshalPortable is a convenience for the wire.
func (c *Config) MarshalPortable() (json.RawMessage, error) {
	b, err := json.Marshal(c.ToPortable())
	return json.RawMessage(b), err
}
