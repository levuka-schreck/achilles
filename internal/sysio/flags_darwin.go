//go:build darwin

package sysio

import "syscall"

// macOS has no O_DIRECT. F_NOCACHE disables the unified buffer cache for
// the descriptor, which is the closest equivalent and what iozone's own
// macOS builds would need.
const (
	oDIRECT         = 0
	oDSYNC          = syscall.O_DSYNC
	oRSYNC          = 0
	directSupported = true
	DirectMechanism = "F_NOCACHE"
)

func postOpenDirect(fd int) error {
	_, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_NOCACHE, 1)
	if e != 0 {
		return e
	}
	return nil
}
