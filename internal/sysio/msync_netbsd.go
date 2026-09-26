//go:build netbsd

package sysio

// NetBSD's Go syscall package does not export msync. The versioned
// __msync13 entry point is number 277 in sys/kern/syscalls.master.
const sysMSYNC = 277
