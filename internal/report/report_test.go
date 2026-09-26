package report

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"achilles/internal/config"
	"achilles/internal/result"
	"achilles/internal/units"
)

func tiny() *result.Result {
	c := config.Defaults()
	c.Mode = config.ModeAuto
	c.FileSizes = []int64{64 * units.KiB, 128 * units.KiB}
	c.RecordSizes = []int64{4 * units.KiB, 8 * units.KiB, 16 * units.KiB}
	c.Groups = []config.Group{config.GWrite}
	c.NoRetest = true
	r := &result.Result{Schema: result.Schema, Config: c, RunID: "t", Metrics: c.ActiveMetrics()}
	kb := map[[2]int64]float64{{64, 4}: 2067979, {64, 8}: 1518251, {64, 16}: 4018152, {128, 4}: 2714132, {128, 8}: 3297617, {128, 16}: 4759253}
	for k, v := range kb {
		r.Cells = append(r.Cells, result.Cell{Metric: "write", FileSize: k[0] * 1024, RecordSize: k[1] * 1024,
			Throughput: result.Stat{Mean: v*1024 + 512, N: 1}, ElapsedNs: result.Stat{Mean: 1e6}})
	}
	return r
}

// The -R section must stay byte-compatible with iozone 3.397, which
// printed exactly this for the same numbers.
func TestExcelTextMatchesUpstreamFormat(t *testing.T) {
	var b bytes.Buffer
	ExcelText(&b, tiny(), "kB")
	want := "\nExcel output is below:\n\n\"Writer report\"\n        \"4\"  \"8\"  \"16\"\n\"64\"   2067979  1518251  4018152 \n\"128\"   2714132  3297617  4759253 \n"
	if b.String() != want {
		t.Fatalf("got:\n%q\nwant:\n%q", b.String(), want)
	}
}

func TestXLSXHasChartsAndParts(t *testing.T) {
	p := filepath.Join(t.TempDir(), "r.xlsx")
	if err := WriteXLSX(p, tiny()); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	have := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		var buf bytes.Buffer
		buf.ReadFrom(rc)
		rc.Close()
		have[f.Name] = buf.String()
	}
	for _, name := range []string{"[Content_Types].xml", "xl/workbook.xml", "xl/styles.xml", "xl/worksheets/sheet2.xml", "xl/charts/chart1.xml", "xl/drawings/drawing1.xml"} {
		if _, ok := have[name]; !ok {
			t.Errorf("missing part %s", name)
		}
	}
	if !strings.Contains(have["xl/charts/chart1.xml"], "<c:surface3DChart>") {
		t.Error("chart is not a 3D surface")
	}
	if !strings.Contains(have["xl/worksheets/sheet2.xml"], `<cfRule type="colorScale"`) {
		t.Error("matrix has no colour scale")
	}
}

func TestHTMLEmbedsDataSafely(t *testing.T) {
	r := tiny()
	r.Label = "</script><script>alert(1)</script>"
	p := filepath.Join(t.TempDir(), "r.html")
	if err := WriteHTML(p, r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	s := string(b)
	if strings.Contains(s, "/*ACHILLES_DATA*/") || strings.Count(s, "<script") != 2 {
		t.Fatalf("payload not embedded safely (script tags: %d)", strings.Count(s, "<script"))
	}
}
