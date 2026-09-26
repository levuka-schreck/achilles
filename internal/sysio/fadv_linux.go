//go:build linux && !s390x

package sysio

// POSIX_FADV_* values for every 64-bit Linux architecture except s390x.
const (
	FadvNormal     = 0
	FadvRandom     = 1
	FadvSequential = 2
	FadvWillNeed   = 3
	FadvDontNeed   = 4
)
