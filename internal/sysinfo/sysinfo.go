// Package sysinfo captures the facts that decide how a benchmark surface
// should be read: the CPU cache hierarchy, memory and the kernel's dirty
// page policy (where the cliffs are), and the filesystem, mount options
// and block device under the test path (what was actually measured).
//
// Results without this context are how "our new array is 40 GB/s" slides
// get made from a page-cache benchmark.
package sysinfo

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Cache is one CPU cache level as seen by CPU 0.
type Cache struct {
	Level      int    `json:"level"`
	Type       string `json:"type"` // Data, Instruction, Unified
	SizeBytes  int64  `json:"size_bytes"`
	SharedCPUs int    `json:"shared_cpus,omitempty"`
}

// Dirty is the kernel writeback policy. Buffered write throughput falls off
// a cliff once a writer's dirty pages exceed the threshold and
// balance_dirty_pages() starts throttling it.
type Dirty struct {
	Ratio                    int   `json:"ratio,omitempty"`
	BackgroundRatio          int   `json:"background_ratio,omitempty"`
	Bytes                    int64 `json:"bytes,omitempty"`
	BackgroundBytes          int64 `json:"background_bytes,omitempty"`
	ExpireCentisecs          int   `json:"expire_centisecs,omitempty"`
	ThresholdBytes           int64 `json:"threshold_bytes,omitempty"`            // estimate
	BackgroundThresholdBytes int64 `json:"background_threshold_bytes,omitempty"` // estimate
}

// Host describes the machine.
type Host struct {
	Hostname     string  `json:"hostname"`
	OS           string  `json:"os"`
	Kernel       string  `json:"kernel"`
	Arch         string  `json:"arch"`
	CPUModel     string  `json:"cpu_model,omitempty"`
	LogicalCPUs  int     `json:"logical_cpus"`
	NUMANodes    int     `json:"numa_nodes,omitempty"`
	Governor     string  `json:"cpu_governor,omitempty"`
	Hypervisor   string  `json:"hypervisor,omitempty"`
	Caches       []Cache `json:"caches,omitempty"`
	MemTotal     int64   `json:"mem_total_bytes,omitempty"`
	MemAvailable int64   `json:"mem_available_bytes,omitempty"`
	PageSize     int     `json:"page_size"`
	Dirty        *Dirty  `json:"dirty,omitempty"`
}

// Device is the block device stack under the filesystem.
type Device struct {
	Name              string   `json:"name"`
	Model             string   `json:"model,omitempty"`
	Stack             []string `json:"stack,omitempty"` // e.g. dm-0 > nvme0n1p2 > nvme0n1
	Rotational        *bool    `json:"rotational,omitempty"`
	Scheduler         string   `json:"scheduler,omitempty"`
	LogicalBlockSize  int64    `json:"logical_block_size,omitempty"`
	PhysicalBlockSize int64    `json:"physical_block_size,omitempty"`
	ReadAheadKB       int64    `json:"read_ahead_kb,omitempty"`
	MaxSectorsKB      int64    `json:"max_sectors_kb,omitempty"`
	NrRequests        int64    `json:"nr_requests,omitempty"`
	WriteCache        string   `json:"write_cache,omitempty"`
}

// Target describes where the test files live.
type Target struct {
	Path         string  `json:"path"`
	FSType       string  `json:"fs_type"`
	MountPoint   string  `json:"mount_point,omitempty"`
	MountSource  string  `json:"mount_source,omitempty"`
	MountOptions string  `json:"mount_options,omitempty"`
	SuperOptions string  `json:"super_options,omitempty"`
	FSBlockSize  int64   `json:"fs_block_size,omitempty"`
	TotalBytes   int64   `json:"total_bytes,omitempty"`
	FreeBytes    int64   `json:"free_bytes,omitempty"`
	Device       *Device `json:"device,omitempty"`
}

// CacheSize returns the size of the first cache matching level and a data
// or unified type, or 0.
func (h *Host) CacheSize(level int) int64 {
	for _, c := range h.Caches {
		if c.Level == level && c.Type != "Instruction" {
			return c.SizeBytes
		}
	}
	return 0
}

// Boundary is a size at which behaviour is expected to change.
type Boundary struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	// Applies lists metric kinds the boundary is relevant to: "read",
	// "write" or "all".
	Applies string `json:"applies"`
	Note    string `json:"note,omitempty"`
}

// Boundaries lists the working-set sizes worth annotating on a surface.
func (h *Host) Boundaries() []Boundary {
	var out []Boundary
	for lvl := 1; lvl <= 4; lvl++ {
		if sz := h.CacheSize(lvl); sz > 0 {
			out = append(out, Boundary{Name: "L" + strconv.Itoa(lvl), Bytes: sz, Applies: "all",
				Note: "CPU cache capacity (per core or per shared domain)"})
		}
	}
	if h.Dirty != nil && h.Dirty.ThresholdBytes > 0 {
		out = append(out, Boundary{Name: "dirty limit", Bytes: h.Dirty.ThresholdBytes, Applies: "write",
			Note: "writers are throttled once dirty pages exceed this (estimate)"})
	}
	if h.MemAvailable > 0 {
		out = append(out, Boundary{Name: "page cache", Bytes: h.MemAvailable, Applies: "read",
			Note: "memory available for caching file data when the run started"})
	}
	return out
}

// Collect gathers host and target information. It never fails; missing
// facts are left empty.
func Collect(path string) (Host, Target) {
	h := Host{Arch: runtime.GOARCH, LogicalCPUs: runtime.NumCPU(), PageSize: os.Getpagesize()}
	h.Hostname, _ = os.Hostname()
	collectHost(&h)
	t := Target{Path: path}
	collectTarget(&t)
	return h, t
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readInt(p string) int64 {
	v, err := strconv.ParseInt(readTrim(p), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// parseSysSize parses sysfs cache sizes like "32K", "1024K", "36M".
func parseSysSize(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := int64(1)
	switch s[len(s)-1] {
	case 'K', 'k':
		mult, s = 1024, s[:len(s)-1]
	case 'M', 'm':
		mult, s = 1<<20, s[:len(s)-1]
	case 'G', 'g':
		mult, s = 1<<30, s[:len(s)-1]
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return v * mult
}

// countCPUList counts CPUs in a list like "0-3,8-11".
func countCPUList(s string) int {
	n := 0
	for _, part := range strings.Split(strings.TrimSpace(s), ",") {
		if part == "" {
			continue
		}
		a, b, isRange := strings.Cut(part, "-")
		if !isRange {
			n++
			continue
		}
		x, e1 := strconv.Atoi(a)
		y, e2 := strconv.Atoi(b)
		if e1 == nil && e2 == nil && y >= x {
			n += y - x + 1
		}
	}
	return n
}

// fsMagic maps statfs f_type to names, for when mountinfo is unavailable.
var fsMagic = map[int64]string{
	0xEF53: "ext2/3/4", 0x58465342: "xfs", 0x9123683E: "btrfs", 0x2FC12FC1: "zfs",
	0x01021994: "tmpfs", 0x6969: "nfs", 0x794C7630: "overlay", 0x00C36400: "ceph",
	0x65735546: "fuse", 0xFF534D42: "cifs", 0xFE534D42: "smb2", 0xF2F52010: "f2fs",
	0xCA451A4E: "bcachefs", 0x47504653: "gpfs", 0x0BD00BD0: "lustre", 0xA501FCF5: "vxfs",
	0x73717368: "squashfs", 0x01021997: "9p", 0x5346544E: "ntfs", 0x4D44: "vfat",
	0x2011BAB0: "exfat", 0x858458F6: "ramfs", 0x6E736673: "nsfs", 0x73636673: "securityfs",
}
