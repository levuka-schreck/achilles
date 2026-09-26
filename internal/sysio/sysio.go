//go:build linux || darwin || freebsd || netbsd || openbsd || windows

package sysio

import "errors"

// ErrUnsupported is returned for features the platform lacks.
var ErrUnsupported = errors.New("not supported on this platform")

// OpenOpts selects access mode and caching/sync semantics.
type OpenOpts struct {
	Read, Write   bool
	Create, Trunc bool
	Direct        bool // O_DIRECT, F_NOCACHE (macOS) or FILE_FLAG_NO_BUFFERING (Windows)
	Sync          bool // O_SYNC / FILE_FLAG_WRITE_THROUGH
	DSync         bool // O_DSYNC
	RSync         bool // O_RSYNC|O_SYNC
	Perm          uint32
}
