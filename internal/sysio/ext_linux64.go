//go:build linux && (amd64 || arm64 || ppc64 || ppc64le || s390x || riscv64 || loong64 || mips64 || mips64le)

package sysio

import (
	"os"
	"syscall"
	"unsafe"
)

// ThreadCPUScope documents what ThreadCPU measures on this platform.
const ThreadCPUScope = "thread"

// VectorMechanism documents how Pwritev/Preadv are implemented.
const VectorMechanism = "pwritev/preadv"

// Fadvise issues posix_fadvise. length 0 means "to end of file".
func (f *File) Fadvise(off, length int64, advice int) error {
	_, _, e := syscall.RawSyscall6(syscall.SYS_FADVISE64, uintptr(f.fd), uintptr(off), uintptr(length), uintptr(advice), 0, 0)
	if e != 0 {
		return f.wrap("fadvise", e)
	}
	return nil
}

// IOVec is a reusable scatter/gather list; allocate it outside timed loops.
type IOVec struct {
	iov  []syscall.Iovec
	bufs [][]byte
}

// NewIOVec allocates room for n segments.
func NewIOVec(n int) *IOVec {
	return &IOVec{iov: make([]syscall.Iovec, n), bufs: make([][]byte, n)}
}

// Set points segment i at b.
func (v *IOVec) Set(i int, b []byte) {
	v.bufs[i] = b
	v.iov[i].Base = &b[0]
	v.iov[i].SetLen(len(b))
}

// Pwritev writes the first cnt segments contiguously at off.
func (f *File) Pwritev(v *IOVec, cnt int, off int64) (int, error) {
	total := segTotal(v.bufs, cnt)
	for {
		r, _, e := syscall.RawSyscall6(syscall.SYS_PWRITEV, uintptr(f.fd), uintptr(unsafe.Pointer(&v.iov[0])), uintptr(cnt), uintptr(off), 0, 0)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return 0, f.wrap("pwritev", e)
		}
		if int(r) < total {
			return f.finishVec(v.bufs, cnt, int(r), off, true)
		}
		return total, nil
	}
}

// Preadv reads the first cnt segments contiguously from off.
func (f *File) Preadv(v *IOVec, cnt int, off int64) (int, error) {
	total := segTotal(v.bufs, cnt)
	for {
		r, _, e := syscall.RawSyscall6(syscall.SYS_PREADV, uintptr(f.fd), uintptr(unsafe.Pointer(&v.iov[0])), uintptr(cnt), uintptr(off), 0, 0)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return 0, f.wrap("preadv", e)
		}
		if int(r) < total {
			return f.finishVec(v.bufs, cnt, int(r), off, false)
		}
		return total, nil
	}
}

// ThreadCPU returns CPU nanoseconds consumed by the calling OS thread:
// the precise total from CLOCK_THREAD_CPUTIME_ID (which brings the
// scheduler's runtime up to date), and the user/system split from
// RUSAGE_THREAD, which only advances at scheduler ticks. The caller must
// hold runtime.LockOSThread.
func ThreadCPU() (totalNs, userNs, sysNs int64) {
	var ru syscall.Rusage
	if _, _, e := syscall.RawSyscall(syscall.SYS_GETRUSAGE, uintptr(syscall.RUSAGE_THREAD), uintptr(unsafe.Pointer(&ru)), 0); e == 0 {
		userNs, sysNs = ru.Utime.Nano(), ru.Stime.Nano()
	}
	var ts syscall.Timespec
	const clockThreadCPUTimeID = 3
	if _, _, e := syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, clockThreadCPUTimeID, uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
		return userNs + sysNs, userNs, sysNs
	}
	return ts.Nano(), userNs, sysNs
}

// PinCurrentThread binds the calling OS thread to one CPU (iozone -P).
func PinCurrentThread(cpu int) error {
	var mask [16]uint64 // 1024 CPUs
	if cpu < 0 || cpu >= len(mask)*64 {
		return syscall.EINVAL
	}
	mask[cpu/64] |= 1 << (uint(cpu) % 64)
	_, _, e := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, uintptr(len(mask)*8), uintptr(unsafe.Pointer(&mask[0])))
	if e != 0 {
		return e
	}
	return nil
}

// DropCachesGlobal flushes dirty data and drops the page cache, dentries
// and inodes system-wide. Requires root.
func DropCachesGlobal() error {
	syscall.Sync()
	return os.WriteFile("/proc/sys/vm/drop_caches", []byte("3\n"), 0)
}

// Madvise applies advice to a mapping (iozone -+A).
func Madvise(b []byte, advice int) error {
	if len(b) == 0 {
		return nil
	}
	return syscall.Madvise(b, advice)
}
