//go:build darwin || freebsd

package sysinfo

import (
	"encoding/binary"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

func sysctlString(name string) string {
	v, err := syscall.Sysctl(name)
	if err != nil {
		return ""
	}
	return strings.TrimRight(v, "\x00")
}

func sysctlInt(name string) int64 {
	v, err := syscall.Sysctl(name)
	if err != nil {
		return 0
	}
	b := []byte(v)
	switch {
	case len(b) >= 8:
		return int64(binary.LittleEndian.Uint64(b[:8]))
	case len(b) >= 4:
		return int64(binary.LittleEndian.Uint32(b[:4]))
	}
	return 0
}

func collectHost(h *Host) {
	h.OS = runtime.GOOS
	h.Kernel = sysctlString("kern.ostype") + " " + sysctlString("kern.osrelease")
	h.CPUModel = sysctlString("machdep.cpu.brand_string")
	if h.CPUModel == "" {
		h.CPUModel = sysctlString("hw.model")
	}
	h.MemTotal = sysctlInt("hw.memsize")
	if h.MemTotal == 0 {
		h.MemTotal = sysctlInt("hw.physmem")
	}
	h.MemAvailable = h.MemTotal // no portable "available"; conservative upper bound
	for lvl, keys := range map[int][]string{
		1: {"hw.l1dcachesize", "hw.perflevel0.l1dcachesize"},
		2: {"hw.l2cachesize", "hw.perflevel0.l2cachesize"},
		3: {"hw.l3cachesize"},
	} {
		for _, k := range keys {
			if v := sysctlInt(k); v > 0 {
				typ := "Unified"
				if lvl == 1 {
					typ = "Data"
				}
				h.Caches = append(h.Caches, Cache{Level: lvl, Type: typ, SizeBytes: v})
				break
			}
		}
	}
}

func collectTarget(t *Target) {
	dir := t.Path
	if abs, err := filepath.Abs(filepath.Dir(dir)); err == nil {
		dir = abs
	}
	var s syscall.Statfs_t
	if syscall.Statfs(dir, &s) != nil {
		return
	}
	t.FSType = cstr(s.Fstypename[:])
	t.MountPoint = cstr(s.Mntonname[:])
	t.MountSource = cstr(s.Mntfromname[:])
	t.FSBlockSize = int64(s.Bsize)
	t.TotalBytes = int64(s.Blocks) * int64(s.Bsize)
	t.FreeBytes = int64(s.Bavail) * int64(s.Bsize)
}

func cstr[T int8 | uint8](b []T) string {
	var sb strings.Builder
	for _, c := range b {
		if c == 0 {
			break
		}
		sb.WriteByte(byte(c))
	}
	return sb.String()
}
