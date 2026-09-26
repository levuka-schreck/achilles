// Package datagen produces the bytes achilles writes, and verifies them on
// the way back.
//
// Why this matters: iozone 3.397 writes zero-filled buffers with an 8-byte
// marker at the start of every 4 KiB page. A 1 MiB file of that compresses
// ~660:1 and every block is a duplicate of every other block. On ZFS (lz4 is
// on by default), btrfs with compression, VDO, or any array with inline
// compression/dedupe, stock iozone mostly measures the compressor.
//
// The default here is incompressible and dedupe-resistant:
//
//   - A per-worker pool (period P >= 4 MiB) of random bytes is generated once.
//     File byte x is served from pool[x mod P], so no memcpy happens in the
//     timed loop and no compression window can see repetition.
//   - Every 4 KiB block of the file begins with a 16-byte stamp:
//     [file offset u64][run nonce u32][write generation u32]. Blocks are
//     therefore unique within a file, across files and across runs, and a
//     rewrite changes content (defeating ZFS nop-write on rewrite passes).
//   - Reads can be verified against the pool and the stamps, catching
//     misdirected writes, stale data from other runs, and corruption.
package datagen

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"

	"achilles/internal/sysio"
)

// Kind selects the data pattern.
type Kind int

const (
	Random   Kind = iota // incompressible, dedupe-resistant (default)
	Classic              // byte-identical to iozone 3.397's default buffers
	Zero                 // all zero bytes
	Compress             // Pct% of each 4 KiB block is zero
	Dedupe               // Pct% of 4 KiB blocks are identical copies
)

const (
	blockSize = 4096
	stampSize = 16
	minPeriod = 4 << 20
	// DefaultCellPeriod is the default repeat distance of random data: at
	// or above every common compression unit (lz4's 64 KiB window, btrfs
	// 128 KiB extents, ZFS records up to 1 MiB) while staying cache-warm,
	// so page-cache-speed cells are not dominated by fetching source data.
	DefaultCellPeriod = 1 << 20
	classicMark       = 0x6d // iozone 3.397's pattern byte (derived from its version string)
)

// Spec is a parsed --pattern value.
type Spec struct {
	Kind Kind
	Pct  int
}

// ParseSpec accepts random | classic | zero | compress:N | dedupe:N.
// "iozone" and "legacy" are accepted as aliases of "classic".
func ParseSpec(s string) (Spec, error) {
	name, arg, hasArg := strings.Cut(strings.ToLower(strings.TrimSpace(s)), ":")
	pct := 0
	if hasArg {
		v, err := strconv.Atoi(strings.TrimSuffix(arg, "%"))
		if err != nil || v < 0 || v > 100 {
			return Spec{}, fmt.Errorf("pattern %q: percentage must be 0-100", s)
		}
		pct = v
	}
	switch name {
	case "", "random":
		return Spec{Kind: Random}, nil
	case "classic", "iozone", "legacy":
		return Spec{Kind: Classic}, nil
	case "zero", "zeros":
		return Spec{Kind: Zero}, nil
	case "compress", "compressible":
		if !hasArg {
			pct = 50
		}
		if pct > 99 {
			pct = 99
		}
		return Spec{Kind: Compress, Pct: pct}, nil
	case "dedupe", "dedup":
		if !hasArg {
			pct = 50
		}
		return Spec{Kind: Dedupe, Pct: pct}, nil
	}
	return Spec{}, fmt.Errorf("unknown pattern %q (want random, classic, zero, compress:N or dedupe:N)", s)
}

func (s Spec) String() string {
	switch s.Kind {
	case Classic:
		return "classic"
	case Zero:
		return "zero"
	case Compress:
		return fmt.Sprintf("compress:%d", s.Pct)
	case Dedupe:
		return fmt.Sprintf("dedupe:%d", s.Pct)
	}
	return "random"
}

// Describe is a one-line human description for reports.
func (s Spec) Describe() string {
	switch s.Kind {
	case Classic:
		return "classic: iozone 3.397 compatible (zero pages with an 8-byte marker; ~660:1 compressible, fully dedupable)"
	case Zero:
		return "all zeros (exercises zero-detection paths)"
	case Compress:
		return fmt.Sprintf("%d%% of each 4 KiB block zeroed (~%.1f:1 compressible), stamped", s.Pct, 100/float64(100-s.Pct))
	case Dedupe:
		return fmt.Sprintf("%d%% of 4 KiB blocks identical (dedupable), rest random and stamped", s.Pct)
	}
	return "random, incompressible, every 4 KiB block uniquely stamped"
}

// Generator serves write buffers and verifies read buffers for one stream.
// It is not safe for concurrent use; each worker owns one.
type Generator struct {
	spec    Spec
	pool    []byte
	period  int64 // pool period (allocation)
	cell    int64 // period in use for the current record size
	minCell int64
	stamp   bool
	dup     []bool
	nonce   uint32
	gen     uint32
}

// New builds a generator able to serve slices up to maxSlice bytes, with up
// to inflight bytes handed out before they are consumed (vectored writes).
// seed and stream make the pool and stamps unique per run and per worker.
func New(spec Spec, maxSlice, inflight int64, seed uint64, stream int) (*Generator, error) {
	return NewWithPeriod(spec, maxSlice, inflight, minPeriod, seed, stream)
}

// NewWithPeriod is New with an explicit minimum pool period, used to bound
// memory when hundreds of workers each need their own pool.
func NewWithPeriod(spec Spec, maxSlice, inflight, period int64, seed uint64, stream int) (*Generator, error) {
	if period < 64<<10 {
		period = 64 << 10
	}
	if inflight < maxSlice {
		inflight = maxSlice
	}
	g := &Generator{spec: spec, nonce: uint32(seed>>32) ^ uint32(seed) ^ uint32(stream)*0x9E3779B9}
	switch spec.Kind {
	case Classic, Zero:
		g.period = blockSize
		size := roundUp(maxSlice, blockSize) + blockSize
		pool, err := sysio.Alloc(int(size))
		if err != nil {
			return nil, err
		}
		g.pool = pool // anonymous mmap memory is already zero
		if spec.Kind == Classic {
			for p := 0; p+8 <= len(pool); p += blockSize {
				for i := 0; i < 8; i++ {
					pool[p+i] = classicMark
				}
			}
		}
		return g, nil
	}

	g.stamp = true
	g.minCell = DefaultCellPeriod
	g.period = roundUp(max(period, 2*inflight), blockSize)
	size := g.period + roundUp(maxSlice, blockSize)
	pool, err := sysio.Alloc(int(size))
	if err != nil {
		return nil, err
	}
	g.pool = pool
	fillRandom(pool[:g.period], seed^uint64(stream+1)*0xD1B54A32D192ED03)

	nblocks := int(g.period / blockSize)
	switch spec.Kind {
	case Compress:
		keep := blockSize * (100 - spec.Pct) / 100
		if keep < stampSize {
			keep = stampSize
		}
		for b := 0; b < nblocks; b++ {
			clear(pool[b*blockSize+keep : (b+1)*blockSize])
		}
	case Dedupe:
		// Duplicate blocks share one fixed body across workers and runs,
		// so they dedupe within a file, across files and across runs.
		g.dup = make([]bool, nblocks)
		canon := make([]byte, blockSize)
		fillRandom(canon, 0x5EED_DED0)
		// Evenly spaced selection: every prefix of the pool (and so every
		// cell period) holds the requested share of duplicate blocks.
		for b := 0; b < nblocks; b++ {
			if (b+1)*spec.Pct/100 > b*spec.Pct/100 {
				g.dup[b] = true
				copy(pool[b*blockSize:], canon)
			}
		}
	}
	// Mirror the head into the tail so any slice starting inside the
	// period is contiguous.
	for i := g.period; i < int64(len(pool)); i++ {
		pool[i] = pool[i%g.period]
	}
	g.cell = g.period
	return g, nil
}

// SetMinCellPeriod changes the smallest repeat distance used by Use.
func (g *Generator) SetMinCellPeriod(p int64) {
	if p > 0 {
		g.minCell = roundUp(p, blockSize)
	}
}

// Use sizes the repeat distance for a record size: at least the minimum
// cell period and twice the bytes in flight, and a multiple of both the
// record size and 4 KiB so record-aligned slices never straddle it.
func (g *Generator) Use(rec, inflight int64) {
	if !g.stamp {
		return
	}
	unit := lcm(rec, blockSize)
	p := roundUp(max(g.minCell, 2*max(rec, inflight)), unit)
	if unit > g.period || p > g.period {
		p = g.period
	}
	g.cell = p
}

// Period returns the repeat distance currently in use.
func (g *Generator) Period() int64 { return g.cell }

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func lcm(a, b int64) int64 { return a / gcd(a, b) * b }

// Close releases the pool.
func (g *Generator) Close() {
	if g != nil && g.pool != nil {
		sysio.Free(g.pool)
		g.pool = nil
	}
}

// Spec returns the pattern in use.
func (g *Generator) Spec() Spec { return g.spec }

// SetGeneration tags subsequent writes (write=1, rewrite=2, ...).
func (g *Generator) SetGeneration(gen uint32) { g.gen = gen }

// Source returns n bytes to write at file offset off. The slice aliases
// the pool; it is valid until the next Source call that maps to the same
// pool range (at least `inflight` bytes of distinct offsets later).
func (g *Generator) Source(off int64, n int) []byte {
	if !g.stamp {
		return g.pool[:n]
	}
	o := off % g.cell
	b := g.pool[o : o+int64(n)]
	end := off + int64(n)
	for bnd := (off + blockSize - 1) &^ (blockSize - 1); bnd+stampSize <= end; bnd += blockSize {
		if g.dup != nil && g.dup[(bnd%g.cell)/blockSize] {
			continue
		}
		p := bnd - off
		binary.LittleEndian.PutUint64(b[p:], uint64(bnd))
		binary.LittleEndian.PutUint32(b[p+8:], g.nonce)
		binary.LittleEndian.PutUint32(b[p+12:], g.gen)
	}
	return b
}

// VerifyError describes the first mismatch in a buffer.
type VerifyError struct {
	Offset int64
	What   string
}

func (e *VerifyError) Error() string {
	return fmt.Sprintf("data mismatch at file offset %d: %s", e.Offset, e.What)
}

// Verify checks buf, read from file offset off, against what this generator
// wrote. The write generation is not checked (partial rewrites make it
// ambiguous); offset, nonce and every body byte are.
func (g *Generator) Verify(buf []byte, off int64) error {
	n := int64(len(buf))
	switch {
	case g.spec.Kind == Classic:
		// iozone reuses one page-periodic buffer, so every record starts at
		// pool[0]; callers verify record-aligned buffers.
		for i := range buf {
			if exp := g.pool[i%blockSize]; buf[i] != exp {
				return &VerifyError{off + int64(i), fmt.Sprintf("byte 0x%02x, want 0x%02x", buf[i], exp)}
			}
		}
		return nil
	case g.spec.Kind == Zero:
		for i, c := range buf {
			if c != 0 {
				return &VerifyError{off + int64(i), fmt.Sprintf("byte 0x%02x, want 0x00", c)}
			}
		}
		return nil
	}
	var want [stampSize]byte
	for pos := int64(0); pos < n; {
		x := off + pos
		blk := x &^ (blockSize - 1)
		segEnd := min(blk+blockSize, off+n)
		bodyFrom := x
		if dupBlk := g.dup != nil && g.dup[(blk%g.cell)/blockSize]; !dupBlk && x < blk+stampSize {
			binary.LittleEndian.PutUint64(want[0:], uint64(blk))
			binary.LittleEndian.PutUint32(want[8:], g.nonce)
			stampEnd := min(blk+stampSize, segEnd)
			for y := x; y < stampEnd; y++ {
				k := y - blk
				if k >= 12 { // generation bytes are not checked
					continue
				}
				if buf[y-off] != want[k] {
					if k < 8 {
						if blk >= off && blk+8 <= off+n {
							got := binary.LittleEndian.Uint64(buf[blk-off:])
							return &VerifyError{blk, fmt.Sprintf("block carries the stamp for offset %d (misdirected, stale or torn write)", got)}
						}
						return &VerifyError{blk, "block stamp does not match its offset (misdirected, stale or torn write)"}
					}
					return &VerifyError{blk, "block written by a different run or worker (nonce mismatch)"}
				}
			}
			bodyFrom = stampEnd
		}
		if bodyFrom < segEnd {
			po := bodyFrom % g.cell
			got := buf[bodyFrom-off : segEnd-off]
			exp := g.pool[po : po+(segEnd-bodyFrom)]
			for i := range got {
				if got[i] != exp[i] {
					return &VerifyError{bodyFrom + int64(i), fmt.Sprintf("body byte 0x%02x, want 0x%02x", got[i], exp[i])}
				}
			}
		}
		pos = segEnd - off
	}
	return nil
}

func roundUp(v, a int64) int64 { return (v + a - 1) / a * a }

func fillRandom(b []byte, seed uint64) {
	r := rand.New(rand.NewPCG(seed, seed^0x6A09E667F3BCC909))
	i := 0
	for ; i+8 <= len(b); i += 8 {
		binary.LittleEndian.PutUint64(b[i:], r.Uint64())
	}
	for ; i < len(b); i++ {
		b[i] = byte(r.Uint64())
	}
}

func splitmix(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}
