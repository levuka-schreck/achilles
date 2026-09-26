//go:build netbsd

package sysio

import "syscall"

const (
	oDIRECT         = syscall.O_DIRECT
	oDSYNC          = syscall.O_DSYNC
	oRSYNC          = 0
	directSupported = true
	DirectMechanism = "O_DIRECT"
)

func postOpenDirect(fd int) error { return nil }
