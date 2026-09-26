//go:build (linux && !(amd64 || arm64 || ppc64 || ppc64le || s390x || riscv64 || loong64 || mips64 || mips64le)) || darwin || freebsd || netbsd || openbsd

package sysio

import "syscall"

// SyscallPath: portable wrappers. macOS in particular does not guarantee a
// raw syscall ABI, so the Go runtime's libc-backed calls are used.
const SyscallPath = "runtime (syscall package)"

func sysRead(fd int, b []byte) (int, error)              { return syscall.Read(fd, b) }
func sysWrite(fd int, b []byte) (int, error)             { return syscall.Write(fd, b) }
func sysPread(fd int, b []byte, off int64) (int, error)  { return syscall.Pread(fd, b, off) }
func sysPwrite(fd int, b []byte, off int64) (int, error) { return syscall.Pwrite(fd, b, off) }
func sysSeek(fd int, off int64, whence int) (int64, error) {
	return syscall.Seek(fd, off, whence)
}

func sysOpen(path string, flags int, perm uint32) (int, error) {
	return syscall.Open(path, flags, perm)
}
func sysClose(fd int) error                 { return syscall.Close(fd) }
func sysFsync(fd int) error                 { return syscall.Fsync(fd) }
func sysFtruncate(fd int, size int64) error { return syscall.Ftruncate(fd, size) }
func sysUnlink(path string) error           { return syscall.Unlink(path) }
func sysMunmap(b []byte) error              { return syscall.Munmap(b) }
func sysFstatSize(fd int) (int64, error) {
	var st syscall.Stat_t
	err := syscall.Fstat(fd, &st)
	return st.Size, err
}
