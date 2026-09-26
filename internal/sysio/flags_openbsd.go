//go:build openbsd

package sysio

import "syscall"

const (
	oDIRECT         = 0
	oDSYNC          = syscall.O_DSYNC
	oRSYNC          = 0
	directSupported = false
	DirectMechanism = "unsupported"
)

func postOpenDirect(fd int) error { return nil }
