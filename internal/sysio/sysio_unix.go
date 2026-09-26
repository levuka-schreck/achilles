//go:build linux || darwin || freebsd || netbsd || openbsd

// Package sysio is the thin, allocation-free layer between the benchmark
// loops and the kernel. It deliberately bypasses os.File: os.File routes
// reads and writes through the runtime poller and adds bookkeeping that is
// invisible in normal programs but measurable at millions of 4 KiB
// operations per second. Every call here is one system call (plus EINTR and
// short-transfer handling), which is what iozone measured too.
package sysio

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

// File is a raw file descriptor.
type File struct {
	fd   int
	path string
}

// Open opens path with the requested semantics.
func Open(path string, o OpenOpts) (*File, error) {
	var flags int
	switch {
	case o.Read && o.Write:
		flags = syscall.O_RDWR
	case o.Write:
		flags = syscall.O_WRONLY
	default:
		flags = syscall.O_RDONLY
	}
	if o.Create {
		flags |= syscall.O_CREAT
	}
	if o.Trunc {
		flags |= syscall.O_TRUNC
	}
	if o.Sync {
		flags |= syscall.O_SYNC
	}
	if o.DSync {
		if oDSYNC == 0 {
			return nil, fmt.Errorf("O_DSYNC: %w", ErrUnsupported)
		}
		flags |= oDSYNC
	}
	if o.RSync {
		if oRSYNC == 0 {
			return nil, fmt.Errorf("O_RSYNC: %w", ErrUnsupported)
		}
		flags |= oRSYNC | syscall.O_SYNC
	}
	if o.Direct {
		if !directSupported {
			return nil, fmt.Errorf("direct I/O: %w", ErrUnsupported)
		}
		flags |= oDIRECT
	}
	flags |= syscall.O_CLOEXEC
	perm := o.Perm
	if perm == 0 {
		perm = 0o640
	}
	var fd int
	var err error
	for {
		fd, err = sysOpen(path, flags, perm)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		if o.Direct && err == syscall.EINVAL {
			return nil, &os.PathError{Op: "open", Path: path,
				Err: fmt.Errorf("%w (this filesystem does not accept O_DIRECT)", err)}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := &File{fd: fd, path: path}
	if o.Direct {
		if err := postOpenDirect(fd); err != nil {
			f.Close()
			return nil, &os.PathError{Op: "direct", Path: path, Err: err}
		}
	}
	return f, nil
}

// Fd returns the descriptor.
func (f *File) Fd() int { return f.fd }

// Path returns the name the file was opened with.
func (f *File) Path() string { return f.path }

// Write writes all of b at the current offset.
func (f *File) Write(b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := sysWrite(f.fd, b[n:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return n, f.wrap("write", err)
		}
		if m <= 0 {
			return n, io.ErrShortWrite
		}
		n += m
	}
	return n, nil
}

// Read fills b from the current offset; io.ErrUnexpectedEOF on a short file.
func (f *File) Read(b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := sysRead(f.fd, b[n:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return n, f.wrap("read", err)
		}
		if m == 0 {
			return n, io.ErrUnexpectedEOF
		}
		n += m
	}
	return n, nil
}

// ReadOnce performs one read(2) with io.Reader semantics (used under
// bufio for the fread tests, where stdio-like buffering is the point).
func (f *File) ReadOnce(b []byte) (int, error) {
	for {
		n, err := sysRead(f.fd, b)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, f.wrap("read", err)
		}
		if n == 0 && len(b) > 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

// Pwrite writes all of b at off.
func (f *File) Pwrite(b []byte, off int64) (int, error) {
	n := 0
	for n < len(b) {
		m, err := sysPwrite(f.fd, b[n:], off+int64(n))
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return n, f.wrap("pwrite", err)
		}
		if m <= 0 {
			return n, io.ErrShortWrite
		}
		n += m
	}
	return n, nil
}

// Pread fills b from off.
func (f *File) Pread(b []byte, off int64) (int, error) {
	n := 0
	for n < len(b) {
		m, err := sysPread(f.fd, b[n:], off+int64(n))
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return n, f.wrap("pread", err)
		}
		if m == 0 {
			return n, io.ErrUnexpectedEOF
		}
		n += m
	}
	return n, nil
}

// Seek repositions the file offset (lseek).
func (f *File) Seek(off int64, whence int) (int64, error) {
	r, err := sysSeek(f.fd, off, whence)
	if err != nil {
		return r, f.wrap("lseek", err)
	}
	return r, nil
}

// Fsync flushes file data and metadata.
func (f *File) Fsync() error {
	for {
		err := sysFsync(f.fd)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return f.wrap("fsync", err)
		}
		return nil
	}
}

// Truncate sets the file length.
func (f *File) Truncate(size int64) error {
	if err := sysFtruncate(f.fd, size); err != nil {
		return f.wrap("ftruncate", err)
	}
	return nil
}

// Size returns the current file length.
func (f *File) Size() (int64, error) {
	sz, err := sysFstatSize(f.fd)
	if err != nil {
		return 0, f.wrap("fstat", err)
	}
	return sz, nil
}

// Close closes the descriptor. Safe to call twice.
func (f *File) Close() error {
	if f == nil || f.fd < 0 {
		return nil
	}
	err := sysClose(f.fd)
	f.fd = -1
	if err != nil {
		return f.wrap("close", err)
	}
	return nil
}

// Lock takes a whole-file advisory lock (iozone -W).
func (f *File) Lock(exclusive bool) error {
	lt := int16(syscall.F_RDLCK)
	if exclusive {
		lt = int16(syscall.F_WRLCK)
	}
	lk := syscall.Flock_t{Type: lt, Whence: io.SeekStart}
	if err := syscall.FcntlFlock(uintptr(f.fd), syscall.F_SETLKW, &lk); err != nil {
		return f.wrap("lock", err)
	}
	return nil
}

// Unlock releases a Lock.
func (f *File) Unlock() error {
	lk := syscall.Flock_t{Type: int16(syscall.F_UNLCK), Whence: io.SeekStart}
	if err := syscall.FcntlFlock(uintptr(f.fd), syscall.F_SETLK, &lk); err != nil {
		return f.wrap("unlock", err)
	}
	return nil
}

// Map maps length bytes of the file shared (iozone -B).
func (f *File) Map(length int64, writable bool) ([]byte, error) {
	prot := syscall.PROT_READ
	if writable {
		prot |= syscall.PROT_WRITE
	}
	b, err := syscall.Mmap(f.fd, 0, int(length), prot, syscall.MAP_SHARED)
	if err != nil {
		return nil, f.wrap("mmap", err)
	}
	return b, nil
}

// Unmap releases a mapping.
func Unmap(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	return sysMunmap(b)
}

// Msync flushes a mapped range; sync selects MS_SYNC over MS_ASYNC.
func Msync(b []byte, sync bool) error {
	if len(b) == 0 {
		return nil
	}
	flag := syscall.MS_ASYNC
	if sync {
		flag = syscall.MS_SYNC
	}
	_, _, e := syscall.Syscall(sysMSYNC, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(flag))
	if e != 0 {
		return e
	}
	return nil
}

// Alloc returns page-aligned anonymous memory outside the Go heap. The
// garbage collector never scans or moves it, and it satisfies O_DIRECT
// alignment for any logical block size up to the page size.
func Alloc(size int) ([]byte, error) {
	if size <= 0 {
		size = 1
	}
	b, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("allocate %d bytes: %w", size, err)
	}
	return b, nil
}

// Free releases memory from Alloc.
func Free(b []byte) { _ = Unmap(b) }

// Remove unlinks path; a missing file is not an error.
func Remove(path string) error {
	if err := sysUnlink(path); err != nil && err != syscall.ENOENT {
		return &os.PathError{Op: "unlink", Path: path, Err: err}
	}
	return nil
}

// FileSize returns a file's length, or ok=false if it cannot be opened.
func FileSize(path string) (int64, bool) {
	fd, err := sysOpen(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, false
	}
	defer sysClose(fd)
	sz, err := sysFstatSize(fd)
	return sz, err == nil
}

// Sync flushes all filesystems (sync(2)).
func Sync() { syscall.Sync() }

func (f *File) wrap(op string, err error) error {
	return &os.PathError{Op: op, Path: f.path, Err: err}
}
