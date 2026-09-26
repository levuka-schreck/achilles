//go:build (linux && !(amd64 || arm64 || ppc64 || ppc64le || s390x || riscv64 || loong64 || mips64 || mips64le)) || darwin || freebsd || netbsd || openbsd

package sysio

import "syscall"

// ThreadCPUScope: without per-thread accounting we fall back to the whole
// process, which also counts Go runtime threads. Results say so.
const ThreadCPUScope = "process"

// VectorMechanism: vectored I/O is emulated with one pwrite/pread per segment.
const VectorMechanism = "emulated (pwrite/pread per segment)"

func (f *File) Fadvise(off, length int64, advice int) error { return ErrUnsupported }

type IOVec struct{ bufs [][]byte }

func NewIOVec(n int) *IOVec          { return &IOVec{bufs: make([][]byte, n)} }
func (v *IOVec) Set(i int, b []byte) { v.bufs[i] = b }

func (f *File) Pwritev(v *IOVec, cnt int, off int64) (int, error) {
	return f.finishVec(v.bufs, cnt, 0, off, true)
}

func (f *File) Preadv(v *IOVec, cnt int, off int64) (int, error) {
	return f.finishVec(v.bufs, cnt, 0, off, false)
}

func ThreadCPU() (totalNs, userNs, sysNs int64) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, 0, 0
	}
	return ru.Utime.Nano() + ru.Stime.Nano(), ru.Utime.Nano(), ru.Stime.Nano()
}

func PinCurrentThread(cpu int) error     { return ErrUnsupported }
func DropCachesGlobal() error            { return ErrUnsupported }
func Madvise(b []byte, advice int) error { return nil }
