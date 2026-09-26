//go:build windows

package sysio

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

// Windows mapping of iozone's primitives:
//
//	O_DIRECT          -> FILE_FLAG_NO_BUFFERING (same alignment rules)
//	O_SYNC/O_DSYNC    -> FILE_FLAG_WRITE_THROUGH
//	pread/pwrite      -> ReadFile/WriteFile with an OVERLAPPED offset
//	fsync             -> FlushFileBuffers
//	mmap/msync        -> CreateFileMapping, MapViewOfFile, FlushViewOfFile
//	fcntl locks       -> LockFileEx/UnlockFileEx
//	drop_caches       -> flush the system file cache, purge the standby list
const (
	DirectMechanism = "FILE_FLAG_NO_BUFFERING"
	ThreadCPUScope  = "thread (GetThreadTimes, scheduler-tick granularity)"
	VectorMechanism = "emulated (positional ReadFile/WriteFile per segment)"
	SyscallPath     = "Win32 (syscall package)"
)

const (
	fileFlagNoBuffering   = 0x20000000
	fileFlagWriteThrough  = 0x80000000
	lockfileExclusiveLock = 0x2
	maxChunk              = 1 << 30 // ReadFile/WriteFile take a 32-bit length
)

var (
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	advapi32                   = syscall.NewLazyDLL("advapi32.dll")
	ntdll                      = syscall.NewLazyDLL("ntdll.dll")
	procLockFileEx             = kernel32.NewProc("LockFileEx")
	procUnlockFileEx           = kernel32.NewProc("UnlockFileEx")
	procGetCurrentThread       = kernel32.NewProc("GetCurrentThread")
	procGetThreadTimes         = kernel32.NewProc("GetThreadTimes")
	procSetThreadAffinityMask  = kernel32.NewProc("SetThreadAffinityMask")
	procSetSystemFileCacheSize = kernel32.NewProc("SetSystemFileCacheSize")
	procGetCurrentProcess      = kernel32.NewProc("GetCurrentProcess")
	procOpenProcessToken       = advapi32.NewProc("OpenProcessToken")
	procLookupPrivilegeValueW  = advapi32.NewProc("LookupPrivilegeValueW")
	procAdjustTokenPrivileges  = advapi32.NewProc("AdjustTokenPrivileges")
	procNtSetSystemInformation = ntdll.NewProc("NtSetSystemInformation")
)

// File is a Win32 file handle.
type File struct {
	h    syscall.Handle
	path string
}

// Open opens path with the requested semantics. Files are always opened
// with FILE_SHARE_DELETE so a test file can be removed while a reader of
// the previous pass is still closing.
func Open(path string, o OpenOpts) (*File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	access := uint32(syscall.GENERIC_READ)
	switch {
	case o.Write && o.Read:
		access = syscall.GENERIC_READ | syscall.GENERIC_WRITE
	case o.Write:
		access = syscall.GENERIC_WRITE
	}
	var disp uint32
	switch {
	case o.Create && o.Trunc:
		disp = syscall.CREATE_ALWAYS
	case o.Create:
		disp = syscall.OPEN_ALWAYS
	case o.Trunc:
		disp = syscall.TRUNCATE_EXISTING
	default:
		disp = syscall.OPEN_EXISTING
	}
	attrs := uint32(syscall.FILE_ATTRIBUTE_NORMAL)
	if o.Direct {
		attrs |= fileFlagNoBuffering
	}
	if o.Sync || o.DSync || o.RSync {
		attrs |= fileFlagWriteThrough
	}
	share := uint32(syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE)
	h, err := syscall.CreateFile(p, access, share, nil, disp, attrs, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &File{h: h, path: path}, nil
}

// Fd returns the handle as an integer.
func (f *File) Fd() int { return int(f.h) }

// Path returns the name the file was opened with.
func (f *File) Path() string { return f.path }

func (f *File) wrap(op string, err error) error {
	return &os.PathError{Op: op, Path: f.path, Err: err}
}

func chunk(b []byte) []byte {
	if len(b) > maxChunk {
		return b[:maxChunk]
	}
	return b
}

// Write writes all of b at the current file pointer.
func (f *File) Write(b []byte) (int, error) {
	n := 0
	for n < len(b) {
		var done uint32
		if err := syscall.WriteFile(f.h, chunk(b[n:]), &done, nil); err != nil {
			return n, f.wrap("write", err)
		}
		if done == 0 {
			return n, io.ErrShortWrite
		}
		n += int(done)
	}
	return n, nil
}

// Read fills b from the current file pointer.
func (f *File) Read(b []byte) (int, error) {
	n := 0
	for n < len(b) {
		var done uint32
		err := syscall.ReadFile(f.h, chunk(b[n:]), &done, nil)
		if err == syscall.ERROR_HANDLE_EOF || (err == nil && done == 0) {
			return n, io.ErrUnexpectedEOF
		}
		if err != nil {
			return n, f.wrap("read", err)
		}
		n += int(done)
	}
	return n, nil
}

// ReadOnce performs one ReadFile with io.Reader semantics.
func (f *File) ReadOnce(b []byte) (int, error) {
	var done uint32
	err := syscall.ReadFile(f.h, chunk(b), &done, nil)
	if err == syscall.ERROR_HANDLE_EOF || (err == nil && done == 0 && len(b) > 0) {
		return 0, io.EOF
	}
	if err != nil {
		return 0, f.wrap("read", err)
	}
	return int(done), nil
}

func overlapped(off int64) *syscall.Overlapped {
	return &syscall.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
}

// Pwrite writes all of b at off (an OVERLAPPED offset on a synchronous
// handle is Windows' positional write).
func (f *File) Pwrite(b []byte, off int64) (int, error) {
	n := 0
	for n < len(b) {
		var done uint32
		if err := syscall.WriteFile(f.h, chunk(b[n:]), &done, overlapped(off+int64(n))); err != nil {
			return n, f.wrap("pwrite", err)
		}
		if done == 0 {
			return n, io.ErrShortWrite
		}
		n += int(done)
	}
	return n, nil
}

// Pread fills b from off.
func (f *File) Pread(b []byte, off int64) (int, error) {
	n := 0
	for n < len(b) {
		var done uint32
		err := syscall.ReadFile(f.h, chunk(b[n:]), &done, overlapped(off+int64(n)))
		if err == syscall.ERROR_HANDLE_EOF || (err == nil && done == 0) {
			return n, io.ErrUnexpectedEOF
		}
		if err != nil {
			return n, f.wrap("pread", err)
		}
		n += int(done)
	}
	return n, nil
}

// Seek moves the file pointer.
func (f *File) Seek(off int64, whence int) (int64, error) {
	r, err := syscall.Seek(f.h, off, whence)
	if err != nil {
		return r, f.wrap("seek", err)
	}
	return r, nil
}

// Fsync flushes file data to the device (FlushFileBuffers).
func (f *File) Fsync() error {
	if err := syscall.FlushFileBuffers(f.h); err != nil {
		return f.wrap("FlushFileBuffers", err)
	}
	return nil
}

// Truncate sets the file length.
func (f *File) Truncate(size int64) error {
	if err := syscall.Ftruncate(f.h, size); err != nil {
		return f.wrap("truncate", err)
	}
	return nil
}

// Size returns the current file length.
func (f *File) Size() (int64, error) {
	var d syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(f.h, &d); err != nil {
		return 0, f.wrap("stat", err)
	}
	return int64(d.FileSizeHigh)<<32 | int64(d.FileSizeLow), nil
}

// Close closes the handle. Safe to call twice.
func (f *File) Close() error {
	if f == nil || f.h == syscall.InvalidHandle {
		return nil
	}
	err := syscall.CloseHandle(f.h)
	f.h = syscall.InvalidHandle
	if err != nil {
		return f.wrap("close", err)
	}
	return nil
}

// Lock takes a whole-file lock (iozone -W).
func (f *File) Lock(exclusive bool) error {
	var flags uintptr
	if exclusive {
		flags = lockfileExclusiveLock
	}
	ov := new(syscall.Overlapped)
	if r, _, e := procLockFileEx.Call(uintptr(f.h), flags, 0, 0xFFFFFFFF, 0xFFFFFFFF, uintptr(unsafe.Pointer(ov))); r == 0 {
		return f.wrap("LockFileEx", e)
	}
	return nil
}

// Unlock releases a Lock.
func (f *File) Unlock() error {
	ov := new(syscall.Overlapped)
	if r, _, e := procUnlockFileEx.Call(uintptr(f.h), 0, 0xFFFFFFFF, 0xFFFFFFFF, uintptr(unsafe.Pointer(ov))); r == 0 {
		return f.wrap("UnlockFileEx", e)
	}
	return nil
}

// Fadvise has no Windows equivalent.
func (f *File) Fadvise(off, length int64, advice int) error { return ErrUnsupported }

// addrToPointer converts an address returned by the OS into a pointer
// without tripping go vet's unsafeptr check.
func addrToPointer(a uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&a)) }

// Map maps length bytes of the file (iozone -B).
func (f *File) Map(length int64, writable bool) ([]byte, error) {
	prot, access := uint32(syscall.PAGE_READONLY), uint32(syscall.FILE_MAP_READ)
	if writable {
		prot, access = syscall.PAGE_READWRITE, syscall.FILE_MAP_WRITE
	}
	mh, err := syscall.CreateFileMapping(f.h, nil, prot, uint32(length>>32), uint32(length), nil)
	if err != nil {
		return nil, f.wrap("CreateFileMapping", err)
	}
	defer syscall.CloseHandle(mh) // the view keeps the mapping alive
	addr, err := syscall.MapViewOfFile(mh, access, 0, 0, uintptr(length))
	if err != nil {
		return nil, f.wrap("MapViewOfFile", err)
	}
	return unsafe.Slice((*byte)(addrToPointer(addr)), int(length)), nil
}

// Unmap releases a mapping.
func Unmap(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	return syscall.UnmapViewOfFile(uintptr(unsafe.Pointer(&b[0])))
}

// Msync writes a mapped range back (FlushViewOfFile). Windows starts the
// write-back for both MS_ASYNC and MS_SYNC semantics; durability needs a
// following Fsync on the file handle.
func Msync(b []byte, sync bool) error {
	if len(b) == 0 {
		return nil
	}
	return syscall.FlushViewOfFile(uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
}

// Alloc returns page-aligned memory, as FILE_FLAG_NO_BUFFERING requires.
// Go's collector never moves heap objects, so an aligned sub-slice of a
// larger allocation stays aligned for its lifetime.
func Alloc(size int) ([]byte, error) {
	if size <= 0 {
		size = 1
	}
	const align = 4096
	raw := make([]byte, size+align)
	off := int((align - uintptr(unsafe.Pointer(&raw[0]))%align) % align)
	return raw[off : off+size : off+size], nil
}

// Free is a no-op: Alloc memory belongs to the Go heap.
func Free(b []byte) {}

// Sync has no unprivileged whole-system equivalent on Windows.
func Sync() {}

// Remove deletes path; a missing file is not an error.
func Remove(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// FileSize returns a file's length, or ok=false if it cannot be read.
func FileSize(path string) (int64, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return st.Size(), true
}

// IOVec is a scatter/gather list; Windows has no positional vectored call
// for buffered handles, so segments are transferred one by one.
type IOVec struct{ bufs [][]byte }

func NewIOVec(n int) *IOVec          { return &IOVec{bufs: make([][]byte, n)} }
func (v *IOVec) Set(i int, b []byte) { v.bufs[i] = b }
func (f *File) Pwritev(v *IOVec, cnt int, off int64) (int, error) {
	return f.finishVec(v.bufs, cnt, 0, off, true)
}
func (f *File) Preadv(v *IOVec, cnt int, off int64) (int, error) {
	return f.finishVec(v.bufs, cnt, 0, off, false)
}

// ThreadCPU returns CPU time of the calling thread. GetThreadTimes is
// updated at scheduler ticks (typically 15.6 ms), so short passes read
// coarsely; results record this in the environment block.
func ThreadCPU() (totalNs, userNs, sysNs int64) {
	h, _, _ := procGetCurrentThread.Call()
	var c, e, k, u syscall.Filetime
	r, _, _ := procGetThreadTimes.Call(h, uintptr(unsafe.Pointer(&c)), uintptr(unsafe.Pointer(&e)),
		uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	if r == 0 {
		return 0, 0, 0
	}
	ft := func(t syscall.Filetime) int64 { return (int64(t.HighDateTime)<<32 | int64(t.LowDateTime)) * 100 }
	userNs, sysNs = ft(u), ft(k)
	return userNs + sysNs, userNs, sysNs
}

// PinCurrentThread binds the calling thread to one CPU (iozone -P). CPUs
// beyond the first 64 (other processor groups) are not addressable here.
func PinCurrentThread(cpu int) error {
	if cpu < 0 || cpu >= 64 {
		return fmt.Errorf("CPU %d: only the first processor group (64 CPUs) can be pinned", cpu)
	}
	h, _, _ := procGetCurrentThread.Call()
	if r, _, e := procSetThreadAffinityMask.Call(h, uintptr(1)<<uint(cpu)); r == 0 {
		return e
	}
	return nil
}

// DropCachesGlobal is Windows' equivalent of Linux drop_caches: shrink the
// system file cache working set, write out the modified list and purge the
// standby list (what RAMMap's "Empty Standby List" does). Needs an
// elevated (Administrator) process.
func DropCachesGlobal() error {
	for _, priv := range []string{"SeIncreaseQuotaPrivilege", "SeProfileSingleProcessPrivilege"} {
		if err := enablePrivilege(priv); err != nil {
			return fmt.Errorf("%s: %w (run from an Administrator prompt)", priv, err)
		}
	}
	if r, _, e := procSetSystemFileCacheSize.Call(^uintptr(0), ^uintptr(0), 0); r == 0 {
		return fmt.Errorf("SetSystemFileCacheSize: %w", e)
	}
	const systemMemoryListInformation = 80
	for _, cmd := range []uint32{3 /* MemoryFlushModifiedList */, 4 /* MemoryPurgeStandbyList */} {
		c := cmd
		if st, _, _ := procNtSetSystemInformation.Call(systemMemoryListInformation, uintptr(unsafe.Pointer(&c)), unsafe.Sizeof(c)); st != 0 {
			return fmt.Errorf("NtSetSystemInformation(%d): NTSTATUS 0x%08X", cmd, uint32(st))
		}
	}
	return nil
}

func enablePrivilege(name string) error {
	const (
		tokenAdjustPrivileges = 0x20
		tokenQuery            = 0x8
		sePrivilegeEnabled    = 0x2
		errorNotAllAssigned   = 1300
	)
	proc, _, _ := procGetCurrentProcess.Call()
	var tok syscall.Handle
	if r, _, e := procOpenProcessToken.Call(proc, tokenAdjustPrivileges|tokenQuery, uintptr(unsafe.Pointer(&tok))); r == 0 {
		return e
	}
	defer syscall.CloseHandle(tok)
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	var tp struct {
		count uint32
		luid  struct {
			low  uint32
			high int32
		}
		attrs uint32
	}
	if r, _, e := procLookupPrivilegeValueW.Call(0, uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&tp.luid))); r == 0 {
		return e
	}
	tp.count, tp.attrs = 1, sePrivilegeEnabled
	r, _, e := procAdjustTokenPrivileges.Call(uintptr(tok), 0, uintptr(unsafe.Pointer(&tp)), 0, 0, 0)
	if r == 0 {
		return e
	}
	if errno, ok := e.(syscall.Errno); ok && errno == errorNotAllAssigned {
		return fmt.Errorf("privilege not held")
	}
	return nil
}

// Madvise has no Windows equivalent worth emulating.
func Madvise(b []byte, advice int) error { return nil }

// EvictFile asks Windows to drop a file's cached pages without
// Administrator rights: flush it, then open and close it non-cached, which
// makes the cache manager flush and purge the file's section. This is best
// effort (other cached handles or mapped views keep pages resident); use
// -I for guaranteed uncached reads, or --drop-caches when elevated.
func EvictFile(path string) error {
	f, err := Open(path, OpenOpts{Read: true, Write: true})
	if err != nil {
		return err
	}
	ferr := f.Fsync()
	f.Close()
	if ferr != nil {
		return ferr
	}
	nc, err := Open(path, OpenOpts{Read: true, Direct: true})
	if err != nil {
		return err
	}
	return nc.Close()
}
