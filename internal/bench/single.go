package bench

import (
	"bufio"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"time"

	"achilles/internal/clock"
	"achilles/internal/config"
	"achilles/internal/datagen"
	"achilles/internal/sysio"
	"achilles/internal/units"
)

const (
	pvecMax      = 16             // iozone PVECMAX
	vecBufMax    = 16 * units.MiB // iozone MAXBUFFERSIZE, caps records per vector call
	disruptEvery = 100            // iozone DISRUPT
)

// single runs the classic one-file, one-thread tests.
type single struct {
	cfg        *config.Config
	path       string
	gen        *datagen.Generator
	rbuf, vbuf []byte
	dbuf       []byte
	purge      *purger
	stop       *stopFlag
	warn       func(string)
	dropFailed bool
	cellTag    string
	bw         map[int64]*bufio.Writer
	br         map[int64]*bufio.Reader
}

// writer/reader reuse one buffer per record size, so the fwrite/fread
// tests do not churn the Go heap (and wake the garbage collector).
func (s *single) writer(f *sysio.File, rec int64) *bufio.Writer {
	if s.bw == nil {
		s.bw = map[int64]*bufio.Writer{}
	}
	w, ok := s.bw[rec]
	if !ok {
		w = bufio.NewWriterSize(f, int(rec))
		s.bw[rec] = w
	}
	w.Reset(f)
	return w
}

func (s *single) reader(f *sysio.File, rec int64) *bufio.Reader {
	if s.br == nil {
		s.br = map[int64]*bufio.Reader{}
	}
	r, ok := s.br[rec]
	if !ok {
		r = bufio.NewReaderSize(onceReader{f}, int(rec))
		s.br[rec] = r
	}
	r.Reset(onceReader{f})
	return r
}

func newSingle(cfg *config.Config, stop *stopFlag, warn func(string)) (*single, error) {
	maxRec := int64(0)
	for _, r := range cfg.RecordSizes {
		maxRec = max(maxRec, r)
	}
	inflight := maxRec
	hasVec := false
	for _, g := range cfg.Groups {
		if g == config.GPwritev || g == config.GPreadv {
			hasVec = true
		}
	}
	if hasVec {
		inflight = max(maxRec, vecBufMax)
	}
	gen, err := datagen.NewWithPeriod(cfg.Pattern, maxRec, inflight, cfg.Pool, cfg.DataSeed, 0)
	if err != nil {
		return nil, err
	}
	gen.SetMinCellPeriod(cfg.Pool)
	s := &single{cfg: cfg, path: cfg.File, gen: gen, stop: stop, warn: warn}
	if s.rbuf, err = sysio.Alloc(int(maxRec)); err != nil {
		return nil, err
	}
	prefault(s.rbuf)
	if s.dbuf, err = sysio.Alloc(4096); err != nil {
		return nil, err
	}
	if hasVec {
		if s.vbuf, err = sysio.Alloc(int(max(maxRec, vecBufMax))); err != nil {
			return nil, err
		}
		prefault(s.vbuf)
	}
	if cfg.Purge {
		if s.purge, err = newPurger(cfg.CacheSize, cfg.CacheLine); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *single) close() {
	s.gen.Close()
	sysio.Free(s.rbuf)
	sysio.Free(s.dbuf)
	if s.vbuf != nil {
		sysio.Free(s.vbuf)
	}
	if s.purge != nil {
		s.purge.close()
	}
}

// prefault touches every page so first-touch page faults stay out of the
// timed loop (iozone's fetchit did the same for its buffers).
func prefault(b []byte) {
	for i := 0; i < len(b); i += 4096 {
		b[i] = 0
	}
}

func (s *single) wopts(create, trunc bool) sysio.OpenOpts {
	c := s.cfg
	return sysio.OpenOpts{Read: true, Write: true, Create: create, Trunc: trunc,
		Direct: c.Direct, Sync: c.OSync, DSync: c.ODSync, RSync: c.ORSync}
}

func (s *single) ropts() sysio.OpenOpts {
	return sysio.OpenOpts{Read: true, Direct: s.cfg.Direct, RSync: s.cfg.ORSync}
}

// runCell executes every selected test group for one (file, record) point.
func (s *single) runCell(fs, rec int64, run int) ([]Pass, error) {
	numrecs := fs / rec
	s.cellTag = fmt.Sprintf("f%s-r%s-run%d", units.Short(fs), units.Short(rec), run)
	inflight := rec
	if s.vbuf != nil {
		inflight = vecCount(numrecs, rec) * rec
	}
	s.gen.Use(rec, inflight)
	var out []Pass
	for _, g := range s.cfg.Groups {
		if err := s.ensureFile(g, numrecs, rec); err != nil {
			return out, err
		}
		var ps []Pass
		var err error
		switch g {
		case config.GWrite:
			ps, err = s.seqWrite(numrecs, rec, false)
		case config.GRead:
			ps, err = s.seqRead(numrecs, rec, false)
		case config.GRandom:
			ps, err = s.random(numrecs, rec)
		case config.GBackward:
			ps, err = s.backward(numrecs, rec)
		case config.GRecRewrite:
			ps, err = s.recordRewrite(numrecs, rec)
		case config.GStride:
			ps, err = s.stride(numrecs, rec)
		case config.GFwrite:
			ps, err = s.fwrite(numrecs, rec)
		case config.GFread:
			ps, err = s.fread(numrecs, rec)
		case config.GPwrite:
			ps, err = s.seqWrite(numrecs, rec, true)
		case config.GPread:
			ps, err = s.seqRead(numrecs, rec, true)
		case config.GPwritev:
			ps, err = s.vecWrite(numrecs, rec)
		case config.GPreadv:
			ps, err = s.vecRead(numrecs, rec)
		default:
			continue
		}
		out = append(out, ps...)
		if err != nil {
			return out, err
		}
		if s.cfg.Rest > 0 {
			time.Sleep(s.cfg.Rest)
		}
	}
	if !s.cfg.KeepFiles {
		sysio.Remove(s.path)
	}
	return out, nil
}

// ensureFile writes the test file (untimed) when a test that needs an
// existing file runs without a preceding writer. iozone simply failed here.
func (s *single) ensureFile(g config.Group, numrecs, rec int64) error {
	switch g {
	case config.GWrite, config.GFwrite, config.GPwrite, config.GPwritev:
		return nil
	}
	want := numrecs * rec
	if sz, ok := sysio.FileSize(s.path); ok && sz == want {
		return nil
	}
	return prepareFile(s.path, want, rec, s.gen, s.cfg.Direct)
}

// prepareFile writes size bytes sequentially and flushes them.
func prepareFile(path string, size, rec int64, gen *datagen.Generator, direct bool) error {
	f, err := sysio.Open(path, sysio.OpenOpts{Write: true, Create: true, Trunc: true, Direct: direct})
	if err != nil {
		return err
	}
	defer f.Close()
	gen.SetGeneration(1)
	for off := int64(0); off < size; off += rec {
		if _, err := f.Write(gen.Source(off, int(rec))); err != nil {
			return err
		}
	}
	return f.Fsync()
}

// evict drops the file from the page cache before a first-pass read test
// when --evict or --drop-caches is set. Re-tests stay cached on purpose.
func (s *single) evict() {
	if s.cfg.DropCaches && !s.dropFailed {
		if err := sysio.DropCachesGlobal(); err != nil {
			s.dropFailed = true
			s.warn(fmt.Sprintf("--drop-caches: %v (needs root); falling back to per-file eviction", err))
		} else {
			return
		}
	}
	if s.cfg.Evict || s.dropFailed {
		if err := sysio.EvictFile(s.path); err != nil && !s.dropFailed {
			s.dropFailed = true
			s.warn(fmt.Sprintf("--evict: %v", err))
		}
	}
}

func (s *single) traceFor(metric string, numrecs int64) *trace {
	if s.cfg.OffsetLatency {
		if name, ok := map[string]string{"write": "wol.dat", "rewrite": "rwol.dat", "read": "rol.dat", "reread": "rrol.dat"}[metric]; ok {
			return newTrace(".", name, true, numrecs)
		}
	}
	if s.cfg.TraceDir != "" {
		return newTrace(s.cfg.TraceDir, metric+"-"+s.cellTag+".csv", false, numrecs)
	}
	return nil
}

func (s *single) madvise(m []byte) {
	if s.cfg.Madvise > 0 {
		// iozone -+A: 0 normal, 1 random, 2 sequential, 3 dontneed, 4 willneed.
		adv := [...]int{0, 1, 2, 4, 3}[s.cfg.Madvise-1]
		_ = sysio.Madvise(m, adv)
	}
}

func (s *single) compute(m *meter) {
	if s.cfg.Compute > 0 {
		m.excluded += clock.Spin(s.cfg.Compute)
	}
}

// verify inlines to a flag check; the work is in verifySlow.
func (s *single) verify(m *meter, p *Pass, buf []byte, off int64) {
	if s.cfg.Verify && p.VerifyErr == nil {
		s.verifySlow(m, p, buf, off)
	}
}

func (s *single) verifySlow(m *meter, p *Pass, buf []byte, off int64) {
	t := clock.Now()
	p.VerifyErr = s.gen.Verify(buf, off)
	m.excluded += clock.Now() - t
}

// disrupt reproduces iozone -K: every 100 ops touch the start of the file
// and come back, perturbing sequential detection and readahead.
func (s *single) disrupt(f *sysio.File) {
	cur, _ := f.Seek(0, io.SeekCurrent)
	n := 1
	if s.cfg.Direct {
		n = 4096
	}
	f.Seek(0, io.SeekStart)
	f.ReadOnce(s.dbuf[:n])
	f.Seek(4096, io.SeekStart)
	f.ReadOnce(s.dbuf[:n])
	f.Seek(cur, io.SeekStart)
}

// finish applies iozone's -e/-c semantics around the end of a pass.
// Returns a cleanup that must run after m.end (untimed flush and close).
func (s *single) finish(f *sysio.File, maddr *[]byte, write bool) func() {
	c := s.cfg
	if c.IncludeFsync {
		if *maddr != nil {
			sysio.Msync(*maddr, true)
		} else {
			f.Fsync()
		}
	}
	if c.FileLock {
		f.Unlock()
	}
	if c.IncludeClose {
		sysio.Unmap(*maddr)
		*maddr = nil
		f.Close()
	}
	return func() {
		if *maddr != nil {
			if write {
				sysio.Msync(*maddr, true)
			}
			sysio.Unmap(*maddr)
			*maddr = nil
		} else if write {
			f.Fsync()
		}
		f.Close()
	}
}

func abort(f *sysio.File, maddr []byte, err error) error {
	sysio.Unmap(maddr)
	f.Close()
	return err
}

// seqWrite: write/rewrite (group 0) and pwrite/re-pwrite (group 9).
func (s *single) seqWrite(numrecs, rec int64, positional bool) ([]Pass, error) {
	c := s.cfg
	names := [2]string{"write", "rewrite"}
	if positional {
		names = [2]string{"pwrite", "repwrite"}
	}
	passes := 2
	if c.NoRetest {
		passes = 1
	}
	filebytes := numrecs * rec
	useMmap := c.Mmap && !positional
	if !c.NoTruncate {
		sysio.Remove(s.path) // fresh inode per cell, as iozone's sanity unlink did
	}
	var out []Pass
	for j := 0; j < passes; j++ {
		f, err := sysio.Open(s.path, s.wopts(j == 0, j == 0 && !c.NoTruncate))
		if err != nil {
			return out, err
		}
		var maddr []byte
		if useMmap {
			if err := f.Truncate(filebytes); err != nil {
				return out, abort(f, nil, err)
			}
			if maddr, err = f.Map(filebytes, true); err != nil {
				return out, abort(f, nil, err)
			}
			s.madvise(maddr)
		}
		f.Fsync()
		if c.FileLock {
			f.Lock(true)
		}
		s.gen.SetGeneration(uint32(j + 1))
		p := Pass{Metric: names[j]}
		m := newMeter(c.Latency, s.traceFor(names[j], numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i++ {
			if s.stop.Load() {
				return out, abort(f, maddr, ErrInterrupted)
			}
			s.compute(m)
			off := i * rec
			src := s.gen.Source(off, int(rec))
			if s.purge != nil {
				s.purge.touch(rec)
			}
			t0 := m.opStart()
			switch {
			case maddr != nil:
				copy(maddr[off:off+rec], src)
				if c.Msync != "" {
					err = sysio.Msync(maddr[off:off+rec], c.Msync == "sync")
				}
			case positional:
				_, err = f.Pwrite(src, off)
			default:
				_, err = f.Write(src)
			}
			m.opEnd(t0, off, int(rec))
			if err != nil {
				return out, abort(f, maddr, err)
			}
		}
		done := s.finish(f, &maddr, true)
		m.end(&p)
		done()
		p.Bytes, p.Ops = filebytes, numrecs
		out = append(out, p)
	}
	return out, nil
}

// seqRead: read/re-read (group 1) and pread/re-pread (group 10).
func (s *single) seqRead(numrecs, rec int64, positional bool) ([]Pass, error) {
	c := s.cfg
	names := [2]string{"read", "reread"}
	if positional {
		names = [2]string{"pread", "repread"}
	}
	passes := 2
	if c.NoRetest {
		passes = 1
	}
	filebytes := numrecs * rec
	buf := s.rbuf[:rec]
	var out []Pass
	for j := 0; j < passes; j++ {
		if j == 0 {
			s.evict()
		}
		f, err := sysio.Open(s.path, s.ropts())
		if err != nil {
			return out, err
		}
		var maddr []byte
		if c.Mmap && !positional {
			if maddr, err = f.Map(filebytes, false); err != nil {
				return out, abort(f, nil, err)
			}
			s.madvise(maddr)
		} else {
			// iozone primes the path with one record, then rewinds.
			if positional {
				f.Pread(buf, 0)
			} else {
				f.Read(buf)
				f.Seek(0, io.SeekStart)
			}
		}
		if c.FileLock {
			f.Lock(false)
		}
		p := Pass{Metric: names[j]}
		m := newMeter(c.Latency, s.traceFor(names[j], numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i++ {
			if s.stop.Load() {
				return out, abort(f, maddr, ErrInterrupted)
			}
			s.compute(m)
			off := i * rec
			if c.Jitter && i%disruptEvery == 0 && maddr == nil && !positional {
				s.disrupt(f)
			}
			if s.purge != nil {
				s.purge.touch(rec)
			}
			t0 := m.opStart()
			switch {
			case maddr != nil:
				copy(buf, maddr[off:off+rec])
			case positional:
				_, err = f.Pread(buf, off)
			default:
				_, err = f.Read(buf)
			}
			m.opEnd(t0, off, int(rec))
			if err != nil {
				return out, abort(f, maddr, err)
			}
			s.verify(m, &p, buf, off)
		}
		done := s.finish(f, &maddr, false)
		m.end(&p)
		done()
		p.Bytes, p.Ops = filebytes, numrecs
		out = append(out, p)
	}
	return out, nil
}

// permutation returns a reproducible shuffle of record numbers: every
// record is visited exactly once, as in iozone's random test.
func permutation(n int64, seed uint64) []uint32 {
	p := make([]uint32, n)
	for i := range p {
		p[i] = uint32(i)
	}
	r := rand.New(rand.NewPCG(seed, uint64(n)))
	r.Shuffle(len(p), func(i, j int) { p[i], p[j] = p[j], p[i] })
	return p
}

// random: random read then random write over the same permutation (group 2).
func (s *single) random(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	filebytes := numrecs * rec
	perm := permutation(numrecs, c.Seed)
	buf := s.rbuf[:rec]
	var out []Pass
	for j := 0; j < 2; j++ { // iozone runs both passes even with -+n
		name := "randread"
		if j == 1 {
			name = "randwrite"
			s.gen.SetGeneration(3)
		} else {
			s.evict()
		}
		f, err := sysio.Open(s.path, s.wopts(false, false))
		if err != nil {
			return out, err
		}
		var maddr []byte
		if c.Mmap {
			if maddr, err = f.Map(filebytes, true); err != nil {
				return out, abort(f, nil, err)
			}
			s.madvise(maddr)
		}
		p := Pass{Metric: name}
		m := newMeter(c.Latency, s.traceFor(name, numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i++ {
			if s.stop.Load() {
				return out, abort(f, maddr, ErrInterrupted)
			}
			s.compute(m)
			off := int64(perm[i]) * rec
			var src []byte
			if j == 1 {
				src = s.gen.Source(off, int(rec))
			}
			if s.purge != nil {
				s.purge.touch(rec)
			}
			t0 := m.opStart()
			if maddr != nil {
				if j == 0 {
					copy(buf, maddr[off:off+rec])
				} else {
					copy(maddr[off:off+rec], src)
					if c.Msync != "" {
						err = sysio.Msync(maddr[off:off+rec], c.Msync == "sync")
					}
				}
			} else {
				if _, err = f.Seek(off, io.SeekStart); err == nil {
					if j == 0 {
						_, err = f.Read(buf)
					} else {
						_, err = f.Write(src)
					}
				}
			}
			m.opEnd(t0, off, int(rec))
			if err != nil {
				return out, abort(f, maddr, err)
			}
			if j == 0 {
				s.verify(m, &p, buf, off)
			}
		}
		done := s.finish(f, &maddr, j == 1)
		m.end(&p)
		done()
		p.Bytes, p.Ops = filebytes, numrecs
		out = append(out, p)
	}
	return out, nil
}

// backward reads the file from the last record to the first (group 3).
func (s *single) backward(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	filebytes := numrecs * rec
	buf := s.rbuf[:rec]
	s.evict()
	f, err := sysio.Open(s.path, s.ropts())
	if err != nil {
		return nil, err
	}
	var maddr []byte
	if c.Mmap {
		if maddr, err = f.Map(filebytes, false); err != nil {
			return nil, abort(f, nil, err)
		}
		s.madvise(maddr)
	}
	p := Pass{Metric: "bkwdread"}
	m := newMeter(c.Latency, s.traceFor(p.Metric, numrecs))
	m.begin()
	for i := int64(0); i < numrecs; i++ {
		if s.stop.Load() {
			return nil, abort(f, maddr, ErrInterrupted)
		}
		s.compute(m)
		off := filebytes - (i+1)*rec
		if s.purge != nil {
			s.purge.touch(rec)
		}
		t0 := m.opStart()
		if maddr != nil {
			copy(buf, maddr[off:off+rec])
		} else if _, err = f.Seek(off, io.SeekStart); err == nil {
			_, err = f.Read(buf)
		}
		m.opEnd(t0, off, int(rec))
		if err != nil {
			return nil, abort(f, maddr, err)
		}
		s.verify(m, &p, buf, off)
	}
	done := s.finish(f, &maddr, false)
	m.end(&p)
	done()
	p.Bytes, p.Ops = filebytes, numrecs
	return []Pass{p}, nil
}

// recordRewrite rewrites record 0 numrecs times (group 4). Each rewrite
// carries a new generation stamp, so it is never a no-op for the filesystem.
func (s *single) recordRewrite(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	f, err := sysio.Open(s.path, s.wopts(false, false))
	if err != nil {
		return nil, err
	}
	var maddr []byte
	if c.Mmap {
		if maddr, err = f.Map(rec, true); err != nil {
			return nil, abort(f, nil, err)
		}
	}
	f.Fsync()
	p := Pass{Metric: "recrewrite"}
	m := newMeter(c.Latency, s.traceFor(p.Metric, numrecs))
	m.begin()
	for i := int64(0); i < numrecs; i++ {
		if s.stop.Load() {
			return nil, abort(f, maddr, ErrInterrupted)
		}
		s.compute(m)
		s.gen.SetGeneration(uint32(0x10000 + i))
		src := s.gen.Source(0, int(rec))
		if s.purge != nil {
			s.purge.touch(rec)
		}
		t0 := m.opStart()
		if maddr != nil {
			copy(maddr[:rec], src)
			if c.Msync != "" {
				err = sysio.Msync(maddr[:rec], c.Msync == "sync")
			}
		} else if _, err = f.Write(src); err == nil {
			_, err = f.Seek(0, io.SeekStart)
		}
		m.opEnd(t0, 0, int(rec))
		if err != nil {
			return nil, abort(f, maddr, err)
		}
	}
	done := s.finish(f, &maddr, true)
	m.end(&p)
	done()
	p.Bytes, p.Ops = numrecs*rec, numrecs
	return []Pass{p}, nil
}

// stride reads records at a fixed stride, wrapping iozone-style (group 5).
func (s *single) stride(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	filebytes := numrecs * rec
	buf := s.rbuf[:rec]
	stride := c.Stride
	s.evict()
	f, err := sysio.Open(s.path, s.ropts())
	if err != nil {
		return nil, err
	}
	var maddr []byte
	if c.Mmap {
		if maddr, err = f.Map(filebytes, false); err != nil {
			return nil, abort(f, nil, err)
		}
		s.madvise(maddr)
	}
	f.Fsync()
	p := Pass{Metric: "strideread"}
	m := newMeter(c.Latency, s.traceFor(p.Metric, numrecs))
	var cp, wrap int64
	m.begin()
	for i := int64(0); i < numrecs; i++ {
		if s.stop.Load() {
			return nil, abort(f, maddr, ErrInterrupted)
		}
		s.compute(m)
		if s.purge != nil {
			s.purge.touch(rec)
		}
		off := cp
		t0 := m.opStart()
		if maddr != nil {
			copy(buf, maddr[cp:cp+rec])
		} else {
			_, err = f.Read(buf)
		}
		cp += rec
		if cp+stride*rec >= filebytes-rec {
			wrap++
			if numrecs <= stride {
				cp = 0
			} else {
				cp = (wrap % numrecs) * rec
			}
		} else {
			cp += stride*rec - rec
		}
		if maddr == nil && err == nil {
			_, err = f.Seek(cp, io.SeekStart)
		}
		m.opEnd(t0, off, int(rec))
		if err != nil {
			return nil, abort(f, maddr, err)
		}
		s.verify(m, &p, buf, off)
	}
	done := s.finish(f, &maddr, false)
	m.end(&p)
	done()
	p.Bytes, p.Ops = filebytes, numrecs
	return []Pass{p}, nil
}

// fwrite: buffered writes through a record-sized buffer, the equivalent of
// iozone's fopen/setvbuf(_IOFBF, reclen)/fwrite (group 6).
func (s *single) fwrite(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	passes := 2
	if c.NoRetest {
		passes = 1
	}
	var out []Pass
	for j := 0; j < passes; j++ {
		name := [2]string{"fwrite", "frewrite"}[j]
		exists := fileExists(s.path)
		// "r+" when the file exists (no truncation), "w+" otherwise.
		f, err := sysio.Open(s.path, sysio.OpenOpts{Read: true, Write: true, Create: !exists, Trunc: !exists})
		if err != nil {
			return out, err
		}
		bw := s.writer(f, rec)
		f.Fsync()
		s.gen.SetGeneration(uint32(5 + j))
		p := Pass{Metric: name}
		m := newMeter(c.Latency, s.traceFor(name, numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i++ {
			if s.stop.Load() {
				return out, abort(f, nil, ErrInterrupted)
			}
			s.compute(m)
			off := i * rec
			src := s.gen.Source(off, int(rec))
			t0 := m.opStart()
			_, err = bw.Write(src)
			m.opEnd(t0, off, int(rec))
			if err != nil {
				return out, abort(f, nil, err)
			}
		}
		if c.IncludeFsync {
			bw.Flush()
			f.Fsync()
		}
		if c.IncludeClose {
			bw.Flush()
			f.Close()
		}
		m.end(&p)
		if !c.IncludeClose {
			bw.Flush()
			f.Fsync()
			f.Close()
		}
		p.Bytes, p.Ops = numrecs*rec, numrecs
		out = append(out, p)
	}
	return out, nil
}

type onceReader struct{ f *sysio.File }

func (r onceReader) Read(b []byte) (int, error) { return r.f.ReadOnce(b) }

// fread: buffered reads through a record-sized buffer (group 7).
func (s *single) fread(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	passes := 2
	if c.NoRetest {
		passes = 1
	}
	buf := s.rbuf[:rec]
	var out []Pass
	for j := 0; j < passes; j++ {
		name := [2]string{"fread", "freread"}[j]
		if j == 0 {
			s.evict()
		}
		f, err := sysio.Open(s.path, sysio.OpenOpts{Read: true})
		if err != nil {
			return out, err
		}
		br := s.reader(f, rec)
		f.Fsync()
		p := Pass{Metric: name}
		m := newMeter(c.Latency, s.traceFor(name, numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i++ {
			if s.stop.Load() {
				return out, abort(f, nil, ErrInterrupted)
			}
			s.compute(m)
			off := i * rec
			t0 := m.opStart()
			_, err = io.ReadFull(br, buf)
			m.opEnd(t0, off, int(rec))
			if err != nil {
				return out, abort(f, nil, err)
			}
			s.verify(m, &p, buf, off)
		}
		if c.IncludeClose {
			f.Close()
		}
		m.end(&p)
		if !c.IncludeClose {
			f.Close()
		}
		p.Bytes, p.Ops = numrecs*rec, numrecs
		out = append(out, p)
	}
	return out, nil
}

func vecCount(numrecs, rec int64) int64 {
	n := int64(pvecMax)
	if lim := vecBufMax / rec; lim < n {
		n = lim
	}
	return max(1, min(n, numrecs))
}

// vecWrite: pwritev/re-pwritev, up to 16 records per call (group 11).
func (s *single) vecWrite(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	nv := vecCount(numrecs, rec)
	iov := sysio.NewIOVec(int(nv))
	passes := 2
	if c.NoRetest {
		passes = 1
	}
	if !c.NoTruncate {
		sysio.Remove(s.path)
	}
	var out []Pass
	for j := 0; j < passes; j++ {
		name := [2]string{"pwritev", "repwritev"}[j]
		f, err := sysio.Open(s.path, s.wopts(j == 0, j == 0 && !c.NoTruncate))
		if err != nil {
			return out, err
		}
		f.Fsync()
		s.gen.SetGeneration(uint32(20 + j))
		p := Pass{Metric: name, Emulated: sysio.VectorMechanism != "pwritev/preadv"}
		m := newMeter(c.Latency, s.traceFor(name, numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i += nv {
			if s.stop.Load() {
				return out, abort(f, nil, ErrInterrupted)
			}
			s.compute(m)
			cnt := min(nv, numrecs-i)
			for k := int64(0); k < cnt; k++ {
				iov.Set(int(k), s.gen.Source((i+k)*rec, int(rec)))
			}
			t0 := m.opStart()
			_, err = f.Pwritev(iov, int(cnt), i*rec)
			m.opEnd(t0, i*rec, int(cnt*rec))
			if err != nil {
				return out, abort(f, nil, err)
			}
		}
		var none []byte
		done := s.finish(f, &none, true)
		m.end(&p)
		done()
		p.Bytes, p.Ops = numrecs*rec, numrecs
		out = append(out, p)
	}
	return out, nil
}

// vecRead: preadv/re-preadv (group 12).
func (s *single) vecRead(numrecs, rec int64) ([]Pass, error) {
	c := s.cfg
	nv := vecCount(numrecs, rec)
	iov := sysio.NewIOVec(int(nv))
	for k := int64(0); k < nv; k++ {
		iov.Set(int(k), s.vbuf[k*rec:(k+1)*rec])
	}
	passes := 2
	if c.NoRetest {
		passes = 1
	}
	var out []Pass
	for j := 0; j < passes; j++ {
		name := [2]string{"preadv", "repreadv"}[j]
		if j == 0 {
			s.evict()
		}
		f, err := sysio.Open(s.path, s.ropts())
		if err != nil {
			return out, err
		}
		p := Pass{Metric: name, Emulated: sysio.VectorMechanism != "pwritev/preadv"}
		m := newMeter(c.Latency, s.traceFor(name, numrecs))
		m.begin()
		for i := int64(0); i < numrecs; i += nv {
			if s.stop.Load() {
				return out, abort(f, nil, ErrInterrupted)
			}
			s.compute(m)
			cnt := min(nv, numrecs-i)
			t0 := m.opStart()
			_, err = f.Preadv(iov, int(cnt), i*rec)
			m.opEnd(t0, i*rec, int(cnt*rec))
			if err != nil {
				return out, abort(f, nil, err)
			}
			if c.Verify {
				for k := int64(0); k < cnt; k++ {
					s.verify(m, &p, s.vbuf[k*rec:(k+1)*rec], (i+k)*rec)
				}
			}
		}
		var none []byte
		done := s.finish(f, &none, false)
		m.end(&p)
		done()
		p.Bytes, p.Ops = numrecs*rec, numrecs
		out = append(out, p)
	}
	return out, nil
}

// defaultWorkerFile names throughput-mode files the way iozone did.
func defaultWorkerFile(base string, i int) string {
	dir := filepath.Dir(base)
	return filepath.Join(dir, fmt.Sprintf("achilles.DUMMY.%d", i))
}
