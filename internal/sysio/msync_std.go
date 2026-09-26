//go:build linux || darwin || freebsd || openbsd

package sysio

import "syscall"

const sysMSYNC = syscall.SYS_MSYNC
