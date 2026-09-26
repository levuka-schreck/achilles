//go:build freebsd

package sysio

import "syscall"

const (
	oDIRECT         = syscall.O_DIRECT
	oDSYNC          = 0
	oRSYNC          = 0
	directSupported = true
	DirectMechanism = "O_DIRECT"
)

func postOpenDirect(fd int) error { return nil }
