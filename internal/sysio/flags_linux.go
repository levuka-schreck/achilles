//go:build linux

package sysio

import "syscall"

const (
	oDIRECT         = syscall.O_DIRECT
	oDSYNC          = syscall.O_DSYNC
	oRSYNC          = syscall.O_RSYNC
	directSupported = true
	// DirectMechanism names how -I is implemented, for the results file.
	DirectMechanism = "O_DIRECT"
)

func postOpenDirect(fd int) error { return nil }
