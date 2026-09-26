//go:build linux && s390x

package sysio

// s390x renumbers DONTNEED/NOREUSE (asm/fadvise.h), a classic portability trap.
const (
	FadvNormal     = 0
	FadvRandom     = 1
	FadvSequential = 2
	FadvWillNeed   = 3
	FadvDontNeed   = 6
)
