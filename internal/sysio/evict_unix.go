//go:build linux || darwin || freebsd || netbsd || openbsd

package sysio

// EvictFile drops a file's pages from the page cache without root:
// flush dirty pages, then POSIX_FADV_DONTNEED over the whole file.
func EvictFile(path string) error {
	f, err := Open(path, OpenOpts{Read: true})
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Fsync(); err != nil {
		return err
	}
	return f.Fadvise(0, 0, FadvDontNeed)
}
