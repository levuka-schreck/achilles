//go:build linux || darwin || freebsd || netbsd || openbsd || windows

package sysio

// segTotal sums the first cnt segment lengths.
func segTotal(bufs [][]byte, cnt int) int {
	t := 0
	for i := 0; i < cnt; i++ {
		t += len(bufs[i])
	}
	return t
}

// finishVec completes a vectored transfer from byte `done` onward using
// positional I/O. It handles short pwritev/preadv results and is the
// whole implementation on platforms without native vectored calls.
func (f *File) finishVec(bufs [][]byte, cnt, done int, off int64, write bool) (int, error) {
	pos := 0
	for i := 0; i < cnt; i++ {
		b := bufs[i]
		if pos+len(b) <= done {
			pos += len(b)
			continue
		}
		skip := 0
		if done > pos {
			skip = done - pos
		}
		var err error
		if write {
			_, err = f.Pwrite(b[skip:], off+int64(pos+skip))
		} else {
			_, err = f.Pread(b[skip:], off+int64(pos+skip))
		}
		if err != nil {
			return pos + skip, err
		}
		pos += len(b)
	}
	return pos, nil
}
