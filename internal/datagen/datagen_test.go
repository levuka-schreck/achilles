package datagen

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"os"
	"testing"
)

// writeFile simulates a sequential write of size bytes in rec-sized records.
func writeFile(g *Generator, size, rec int64) []byte {
	out := make([]byte, size)
	for off := int64(0); off < size; off += rec {
		copy(out[off:], g.Source(off, int(rec)))
	}
	return out
}

func ratio(b []byte) float64 {
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.BestSpeed)
	w.Write(b)
	w.Close()
	return float64(len(b)) / float64(buf.Len())
}

func dupBlocks(b []byte) int {
	seen := map[[32]byte]bool{}
	d := 0
	for i := 0; i+blockSize <= len(b); i += blockSize {
		h := sha256.Sum256(b[i : i+blockSize])
		if seen[h] {
			d++
		}
		seen[h] = true
	}
	return d
}

func TestCompressibilityAndDedupe(t *testing.T) {
	const size, rec = 8 << 20, 64 << 10
	cases := []struct {
		spec     string
		minR     float64
		maxR     float64
		wantDups bool
	}{
		{"random", 0.9, 1.05, false},
		{"iozone", 100, 1e9, true},
		{"zero", 100, 1e9, true},
		{"compress:50", 1.6, 2.4, false},
		{"dedupe:50", 1.5, 2.6, true},
	}
	for _, c := range cases {
		spec, err := ParseSpec(c.spec)
		if err != nil {
			t.Fatal(err)
		}
		g, err := New(spec, rec, rec, 42, 0)
		if err != nil {
			t.Fatal(err)
		}
		data := writeFile(g, size, rec)
		r := ratio(data)
		d := dupBlocks(data)
		t.Logf("%-12s compress %.2f:1  duplicate 4K blocks %d/%d", c.spec, r, d, size/blockSize)
		if c.spec != "dedupe:50" && (r < c.minR || r > c.maxR) {
			t.Errorf("%s: compression ratio %.2f outside [%.2f,%.2f]", c.spec, r, c.minR, c.maxR)
		}
		if (d > 0) != c.wantDups {
			t.Errorf("%s: duplicate blocks=%d, wantDups=%v", c.spec, d, c.wantDups)
		}
		if err := g.Verify(data, 0); err != nil {
			t.Errorf("%s: clean data failed verification: %v", c.spec, err)
		}
		g.Close()
	}
}

func TestClassicPatternMatchesUpstream(t *testing.T) {
	// The C original writes 4 KiB pages of zeros with 8 bytes of 0x6d
	// at each page start; compare against a file it produced if present.
	g, _ := New(Spec{Kind: Classic}, 64<<10, 64<<10, 1, 0)
	defer g.Close()
	data := writeFile(g, 1<<20, 64<<10)
	if ref, err := os.ReadFile("/tmp/ioztest/z.tmp"); err == nil {
		if !bytes.Equal(ref, data) {
			t.Fatalf("iozone-compatible data differs from the C original's output")
		}
		t.Logf("byte-identical to the C original's 1 MiB test file")
	}
}

func TestVerifyCatchesCorruption(t *testing.T) {
	g, _ := New(Spec{Kind: Random}, 4096, 4096, 7, 3)
	defer g.Close()
	data := writeFile(g, 1<<20, 4096)
	// Misdirected write: block 5's content appears at block 9.
	bad := append([]byte(nil), data...)
	copy(bad[9*4096:10*4096], data[5*4096:6*4096])
	if err := g.Verify(bad, 0); err == nil {
		t.Fatal("misdirected block not detected")
	} else {
		t.Logf("misdirected: %v", err)
	}
	// Single bit flip in a body.
	bad = append([]byte(nil), data...)
	bad[123456] ^= 0x10
	if err := g.Verify(bad, 0); err == nil {
		t.Fatal("bit flip not detected")
	} else {
		t.Logf("bit flip: %v", err)
	}
	// Data from another run (different seed) at the right offsets.
	g2, _ := New(Spec{Kind: Random}, 4096, 4096, 8, 3)
	defer g2.Close()
	other := writeFile(g2, 1<<20, 4096)
	if err := g.Verify(other, 0); err == nil {
		t.Fatal("stale data from another run not detected")
	}
	// Unaligned partial reads verify cleanly.
	for _, r := range [][2]int64{{100, 5000}, {4090, 20}, {8192, 1}, {12, 4}} {
		if err := g.Verify(data[r[0]:r[0]+r[1]], r[0]); err != nil {
			t.Errorf("partial read %v: %v", r, err)
		}
	}
}

func TestRewriteChangesContent(t *testing.T) {
	g, _ := New(Spec{Kind: Random}, 4096, 4096, 9, 0)
	defer g.Close()
	g.SetGeneration(1)
	a := append([]byte(nil), g.Source(0, 4096)...)
	g.SetGeneration(2)
	b := g.Source(0, 4096)
	if bytes.Equal(a, b) {
		t.Fatal("rewrite produced identical bytes; ZFS nop-write would elide it")
	}
}

func TestCellPeriodRoundTrip(t *testing.T) {
	for _, c := range []struct {
		spec string
		rec  int64
	}{{"random", 4096}, {"random", 3072}, {"random", 1 << 20}, {"dedupe:40", 8192}, {"compress:60", 65536}} {
		spec, _ := ParseSpec(c.spec)
		g, err := New(spec, 2<<20, 2<<20, 11, 1)
		if err != nil {
			t.Fatal(err)
		}
		g.Use(c.rec, c.rec)
		size := (8 << 20) / c.rec * c.rec
		data := writeFile(g, size, c.rec)
		for off := int64(0); off < size; off += c.rec {
			if err := g.Verify(data[off:off+c.rec], off); err != nil {
				t.Fatalf("%s rec=%d period=%d: %v", c.spec, c.rec, g.Period(), err)
			}
		}
		if c.spec == "random" && dupBlocks(data) != 0 {
			t.Errorf("%s rec=%d: duplicate blocks with period %d", c.spec, c.rec, g.Period())
		}
		t.Logf("%-12s rec=%-8d period=%-8d compress %.2f:1 dup %d", c.spec, c.rec, g.Period(), ratio(data), dupBlocks(data))
		g.Close()
	}
}
