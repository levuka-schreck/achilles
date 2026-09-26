// Package result defines the canonical, versioned JSON result format.
// Every other output (classic text, CSV, XLSX, HTML) is a view of this.
// Units are always base SI: bytes, nanoseconds, bytes per second.
package result

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"achilles/internal/clock"
	"achilles/internal/config"
	"achilles/internal/hist"
	"achilles/internal/sysinfo"
)

// Schema identifies this format; bump on incompatible change.
const Schema = "achilles/result/v1"

// Tool identifies the producer.
type Tool struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Upstream  string `json:"upstream"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
}

// Env records how facilities were provided on this platform.
type Env struct {
	DirectIO string            `json:"direct_io"`
	CPUScope string            `json:"cpu_accounting"`
	VectorIO string            `json:"vector_io"`
	Syscalls string            `json:"syscalls"`
	Timer    clock.Calibration `json:"timer"`
}

// Stat summarizes one value across repeated runs.
type Stat struct {
	Mean   float64 `json:"mean"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	StdDev float64 `json:"stddev,omitempty"`
	CV     float64 `json:"cv,omitempty"` // stddev/mean
	N      int     `json:"n"`
}

// NewStat computes a Stat from samples.
func NewStat(xs []float64) Stat {
	s := Stat{N: len(xs)}
	if len(xs) == 0 {
		return s
	}
	s.Min, s.Max = math.Inf(1), math.Inf(-1)
	for _, x := range xs {
		s.Mean += x
		s.Min = math.Min(s.Min, x)
		s.Max = math.Max(s.Max, x)
	}
	s.Mean /= float64(len(xs))
	if len(xs) > 1 {
		var ss float64
		for _, x := range xs {
			ss += (x - s.Mean) * (x - s.Mean)
		}
		s.StdDev = math.Sqrt(ss / float64(len(xs)-1))
		if s.Mean > 0 {
			s.CV = s.StdDev / s.Mean
		}
	}
	return s
}

// Cell flags.
const (
	FlagShort     = "short"    // timed region below the reliability threshold
	FlagNoisy     = "noisy"    // coefficient of variation above 10% across runs
	FlagVerifyErr = "verify"   // data verification failed
	FlagEmulated  = "emulated" // facility emulated on this platform
)

// Cell is one metric at one (file size, record size) point.
type Cell struct {
	Metric     string        `json:"metric"`
	FileSize   int64         `json:"file_size"`
	RecordSize int64         `json:"record_size"`
	Bytes      int64         `json:"bytes"`
	Ops        int64         `json:"ops"`
	Throughput Stat          `json:"throughput_bps"`
	OpsPerSec  Stat          `json:"ops_per_sec"`
	ElapsedNs  Stat          `json:"elapsed_ns"`
	CPUUtil    *Stat         `json:"cpu_util,omitempty"` // fraction of one CPU
	CPUUserNs  int64         `json:"cpu_user_ns,omitempty"`
	CPUSysNs   int64         `json:"cpu_sys_ns,omitempty"`
	Latency    *hist.Summary `json:"latency,omitempty"`
	Flags      []string      `json:"flags,omitempty"`
	Error      string        `json:"error,omitempty"`
}

// Worker is one throughput-mode worker's view of a test.
type Worker struct {
	ID          int     `json:"id"`
	Node        string  `json:"node,omitempty"` // cluster mode: which node ran it
	File        string  `json:"file"`
	Role        string  `json:"role,omitempty"` // mixed workload: reader/writer
	Bytes       int64   `json:"bytes"`          // counted before the stonewall
	TotalBytes  int64   `json:"total_bytes"`    // everything transferred
	Ops         int64   `json:"ops"`
	ElapsedNs   int64   `json:"elapsed_ns"`
	Throughput  float64 `json:"throughput_bps"`
	Completion  float64 `json:"completion"` // counted bytes / planned bytes
	Stonewalled bool    `json:"stonewalled"`
	CPUUserNs   int64   `json:"cpu_user_ns,omitempty"`
	CPUSysNs    int64   `json:"cpu_sys_ns,omitempty"`
}

// ThroughputTest is one test at one worker count.
type ThroughputTest struct {
	Metric       string        `json:"metric"`
	Workers      int           `json:"workers"`
	FileSize     int64         `json:"file_size"`
	RecordSize   int64         `json:"record_size"`
	ChildrenBps  float64       `json:"children_bps"` // sum of per-worker rates (iozone "children see")
	ParentBps    float64       `json:"parent_bps"`   // counted bytes / parent wall time
	MinBps       float64       `json:"min_bps"`
	MaxBps       float64       `json:"max_bps"`
	AvgBps       float64       `json:"avg_bps"`
	MinXferBytes int64         `json:"min_xfer_bytes"`
	ParentNs     int64         `json:"parent_elapsed_ns"`
	CPUUtil      float64       `json:"cpu_util,omitempty"` // total CPU / parent wall time, in CPUs
	Latency      *hist.Summary `json:"latency,omitempty"`
	WorkerDetail []Worker      `json:"worker_detail"`
	Warnings     []string      `json:"warnings,omitempty"`
}

// Node is one machine in a distributed run.
type Node struct {
	Name        string `json:"name"`              // host as written in the cluster file
	Host        string `json:"host"`              // hostname as the node sees itself
	Platform    string `json:"platform"`          // os-arch
	Version     string `json:"version"`           // achilles version on that node
	WorkDir     string `json:"workdir"`           // where it ran the test
	FSType      string `json:"fs_type,omitempty"` // filesystem under the test file
	Device      string `json:"device,omitempty"`  // backing device, when known
	CPUs        int    `json:"cpus,omitempty"`    // logical CPUs
	MemBytes    int64  `json:"mem_bytes,omitempty"`
	ClockSkewNs int64  `json:"clock_skew_ns"`    // node clock minus master clock
	RTTNs       int64  `json:"rtt_ns,omitempty"` // best control round trip seen
	Workers     int    `json:"workers"`          // workers this node ran
}

// Finding is an automated observation.
type Finding struct {
	Severity string `json:"severity"` // info, notice, warning
	Metric   string `json:"metric,omitempty"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

// Result is a complete run.
type Result struct {
	Schema      string             `json:"schema"`
	Tool        Tool               `json:"tool"`
	RunID       string             `json:"run_id"`
	Label       string             `json:"label,omitempty"`
	Started     time.Time          `json:"started"`
	Finished    time.Time          `json:"finished"`
	Interrupted bool               `json:"interrupted,omitempty"`
	Config      *config.Config     `json:"config"`
	Pattern     string             `json:"pattern_description"`
	Env         Env                `json:"env"`
	Host        sysinfo.Host       `json:"host"`
	Target      sysinfo.Target     `json:"target"`
	Boundaries  []sysinfo.Boundary `json:"boundaries,omitempty"`
	Metrics     []config.Metric    `json:"metrics"`
	Cells       []Cell             `json:"cells,omitempty"`
	Throughput  []ThroughputTest   `json:"throughput,omitempty"`
	Nodes       []Node             `json:"nodes,omitempty"` // cluster mode: the machines that ran it
	Findings    []Finding          `json:"findings,omitempty"`
	Warnings    []string           `json:"warnings,omitempty"`
}

// Save writes indented JSON.
func (r *Result) Save(path string) error {
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Load reads and validates a result file.
func Load(path string) (*Result, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: not an achilles result: %w", path, err)
	}
	if r.Schema != Schema {
		return nil, fmt.Errorf("%s: schema %q, want %q", path, r.Schema, Schema)
	}
	return &r, nil
}

// Lookup finds a cell.
func (r *Result) Lookup(metric string, file, rec int64) *Cell {
	for i := range r.Cells {
		c := &r.Cells[i]
		if c.Metric == metric && c.FileSize == file && c.RecordSize == rec {
			return c
		}
	}
	return nil
}
