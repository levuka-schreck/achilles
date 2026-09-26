//go:build linux && (amd64 || arm64 || ppc64 || ppc64le || s390x || riscv64 || loong64 || mips64 || mips64le)

package sysio

import (
	"syscall"
	"unsafe"
)

// SyscallPath documents how hot-path I/O reaches the kernel.
//
// Go's syscall.Read/Write wrap every call in entersyscall/exitsyscall so a
// blocking call can hand its scheduler slot to other goroutines. Measured
// on a cached 4 KiB pread that costs ~140 ns per call (C: ~360 ns,
// syscall.Pread: ~500 ns, RawSyscall: ~360 ns), which made a Go port read
// 15-30% slower than the C original for reasons unrelated to storage.
// Benchmark workers never need the handoff: each one owns a locked OS
// thread and a dedicated GOMAXPROCS slot. So the per-operation calls go
// straight to the kernel; open, fsync and close keep the standard path.
const SyscallPath = "direct (RawSyscall on hot paths)"

var zeroByte byte

func bufPtr(b []byte) uintptr {
	if len(b) == 0 {
		return uintptr(unsafe.Pointer(&zeroByte))
	}
	return uintptr(unsafe.Pointer(&b[0]))
}

func errno(e syscall.Errno) error {
	if e != 0 {
		return e
	}
	return nil
}

func sysRead(fd int, b []byte) (int, error) {
	r, _, e := syscall.RawSyscall(syscall.SYS_READ, uintptr(fd), bufPtr(b), uintptr(len(b)))
	return int(r), errno(e)
}

func sysWrite(fd int, b []byte) (int, error) {
	r, _, e := syscall.RawSyscall(syscall.SYS_WRITE, uintptr(fd), bufPtr(b), uintptr(len(b)))
	return int(r), errno(e)
}

func sysPread(fd int, b []byte, off int64) (int, error) {
	r, _, e := syscall.RawSyscall6(syscall.SYS_PREAD64, uintptr(fd), bufPtr(b), uintptr(len(b)), uintptr(off), 0, 0)
	return int(r), errno(e)
}

func sysPwrite(fd int, b []byte, off int64) (int, error) {
	r, _, e := syscall.RawSyscall6(syscall.SYS_PWRITE64, uintptr(fd), bufPtr(b), uintptr(len(b)), uintptr(off), 0, 0)
	return int(r), errno(e)
}

func sysSeek(fd int, off int64, whence int) (int64, error) {
	r, _, e := syscall.RawSyscall(syscall.SYS_LSEEK, uintptr(fd), uintptr(off), uintptr(whence))
	return int64(r), errno(e)
}

// The rest of the benchmark thread's syscalls also bypass the scheduler.
// Measured cause: any standard-path syscall that blocks for more than
// 20 us (fsync, open with O_TRUNC, unlink of a large file, close) lets the
// runtime's sysmon thread retake the P and then poll every 20 us, backing
// off only over tens of milliseconds. On a machine with few CPUs each of
// those wakeups preempts the benchmark thread; a 16 MiB cached re-read
// dropped from 18 GB/s to 12 GB/s with 16-32 involuntary context switches
// per pass. Keeping every call raw keeps sysmon asleep.

var atFDCWD = -100

func sysOpen(path string, flags int, perm uint32) (int, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	r, _, e := syscall.RawSyscall6(syscall.SYS_OPENAT, uintptr(atFDCWD), uintptr(unsafe.Pointer(p)), uintptr(flags), uintptr(perm), 0, 0)
	return int(r), errno(e)
}

func sysClose(fd int) error {
	_, _, e := syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(fd), 0, 0)
	return errno(e)
}

func sysFsync(fd int) error {
	_, _, e := syscall.RawSyscall(syscall.SYS_FSYNC, uintptr(fd), 0, 0)
	return errno(e)
}

func sysFtruncate(fd int, size int64) error {
	_, _, e := syscall.RawSyscall(syscall.SYS_FTRUNCATE, uintptr(fd), uintptr(size), 0)
	return errno(e)
}

func sysFstatSize(fd int) (int64, error) {
	var st syscall.Stat_t
	_, _, e := syscall.RawSyscall(syscall.SYS_FSTAT, uintptr(fd), uintptr(unsafe.Pointer(&st)), 0)
	return st.Size, errno(e)
}

func sysUnlink(path string) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	_, _, e := syscall.RawSyscall(syscall.SYS_UNLINKAT, uintptr(atFDCWD), uintptr(unsafe.Pointer(p)), 0)
	return errno(e)
}

func sysMunmap(b []byte) error {
	_, _, e := syscall.RawSyscall(syscall.SYS_MUNMAP, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0)
	return errno(e)
}
