//go:build !linux

package sysio

const (
	FadvNormal     = 0
	FadvRandom     = 1
	FadvSequential = 2
	FadvWillNeed   = 3
	FadvDontNeed   = 4
)
