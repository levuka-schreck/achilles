package report

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"achilles/internal/config"
	"achilles/internal/result"
	"achilles/internal/units"
)

// This file writes Office Open XML by hand: achilles has no third-party
// dependencies. The workbook replaces iozone's Excel macro: every metric
// gets a matrix sheet with a native colour-scale heatmap and a native 3D
// surface chart, so the charts exist the moment Excel opens the file.
//
// Chart XML follows the ECMA-376 element order exactly; Excel rejects
// out-of-order children with a "repair" prompt.

// Cell styles (indexes into cellXfs in styles.xml).
const (
	stNormal = iota
	stBold
	stNum1   // #,##0.0
	stTitle  // 14pt bold
	stHeader // bold on tint, centred
	stWrap
	stPct // 0.0%
	stNote
	stNum0 // #,##0
)

type xcell struct {
	v     any // string, float64, int64 or nil
	style int
}

type xseries struct {
	name    string
	nameRef string
	valRef  string
	vals    []float64 // NaN = not measured
}

type xchart struct {
	kind                         string // "surface" or "line"
	title                        string
	catRef                       string
	cats                         []string
	series                       []xseries
	catTitle, serTitle, valTitle string
	fromRow, fromCol             int
	toRow, toCol                 int
}

type xsheet struct {
	name   string
	rows   map[int][]xcell // 1-based row -> cells from column A
	widths []float64
	cond   string // colour-scale range, e.g. "B4:J17"
	chart  *xchart
	freeze int // freeze this many top rows
}

func (s *xsheet) set(row, col int, v any, style int) {
	if s.rows == nil {
		s.rows = map[int][]xcell{}
	}
	r := s.rows[row]
	for len(r) <= col {
		r = append(r, xcell{})
	}
	r[col] = xcell{v, style}
	s.rows[row] = r
}

func colName(i int) string { // 0 -> A
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('A'+(i-1)%26)) + s
	}
	return s
}

func ref(row, col int) string { return colName(col) + strconv.Itoa(row) }

func absRef(sheet string, r1, c1, r2, c2 int) string {
	q := "'" + strings.ReplaceAll(sheet, "'", "''") + "'"
	a := fmt.Sprintf("$%s$%d", colName(c1), r1)
	if r1 == r2 && c1 == c2 {
		return q + "!" + a
	}
	return q + "!" + a + fmt.Sprintf(":$%s$%d", colName(c2), r2)
}

func esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func num(v float64) string { return strconv.FormatFloat(v, 'g', 10, 64) }

// sheetName makes a valid, unique worksheet name.
func sheetName(s string, used map[string]bool) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`[]:*?/\`, r) {
			return '-'
		}
		return r
	}, s)
	if len(s) > 31 {
		s = s[:31]
	}
	base, n := s, 2
	for used[strings.ToLower(s)] {
		suffix := fmt.Sprintf(" (%d)", n)
		if len(base)+len(suffix) > 31 {
			base = base[:31-len(suffix)]
		}
		s, n = base+suffix, n+1
	}
	used[strings.ToLower(s)] = true
	return s
}

// WriteXLSX writes the workbook for one result.
func WriteXLSX(path string, r *result.Result) error {
	used := map[string]bool{}
	var sheets []*xsheet
	sheets = append(sheets, summarySheet(r, used))
	if len(r.Cells) > 0 {
		for _, m := range r.Metrics {
			if s := metricSheet(r, m, used); s != nil {
				sheets = append(sheets, s)
			}
		}
		sheets = append(sheets, dataSheet(r, used))
	}
	if len(r.Throughput) > 0 {
		sheets = append(sheets, throughputSheet(r, used))
	}
	return writePackage(path, sheets, r)
}

func summarySheet(r *result.Result, used map[string]bool) *xsheet {
	s := &xsheet{name: sheetName("Summary", used), widths: []float64{26, 110}}
	row := 1
	title := "achilles results"
	if r.Label != "" {
		title += ": " + r.Label
	}
	s.set(row, 0, title, stTitle)
	row += 2
	kv := func(k, v string) {
		if v == "" {
			return
		}
		s.set(row, 0, k, stBold)
		s.set(row, 1, v, stWrap)
		row++
	}
	c := r.Config
	kv("Measured", r.Started.Local().Format("2 Jan 2006 15:04 MST"))
	kv("Host", strings.TrimSpace(r.Host.Hostname+", "+r.Host.OS+", "+r.Host.Kernel))
	kv("CPU", fmt.Sprintf("%s, %d logical CPUs", r.Host.CPUModel, r.Host.LogicalCPUs))
	var caches []string
	for _, ca := range r.Host.Caches {
		if ca.Type != "Instruction" {
			caches = append(caches, fmt.Sprintf("L%d %s", ca.Level, units.Human(ca.SizeBytes)))
		}
	}
	kv("CPU caches", strings.Join(caches, ", "))
	if r.Host.MemTotal > 0 {
		kv("Memory", fmt.Sprintf("%s total, %s available at start", units.Human(r.Host.MemTotal), units.Human(r.Host.MemAvailable)))
	}
	if d := r.Host.Dirty; d != nil && d.ThresholdBytes > 0 {
		kv("Dirty page limit", fmt.Sprintf("about %s (vm.dirty_ratio %d%%)", units.Human(d.ThresholdBytes), d.Ratio))
	}
	t := r.Target
	kv("Target", fmt.Sprintf("%s (%s on %s)", t.Path, t.FSType, t.MountPoint))
	kv("Mount options", t.MountOptions)
	if d := t.Device; d != nil {
		dev := d.Name
		if d.Model != "" {
			dev += ", " + d.Model
		}
		if d.Scheduler != "" {
			dev += ", scheduler " + d.Scheduler
		}
		kv("Device", dev)
	}
	kv("Data pattern", r.Pattern)
	kv("Command line", c.CommandLine)
	mode := string(c.Mode)
	if c.Direct {
		mode += ", O_DIRECT"
	}
	if c.IncludeFsync {
		mode += ", fsync included in timing"
	}
	kv("Mode", mode)
	kv("Runs per cell", strconv.Itoa(c.Runs))
	kv("Units", "Throughput in MiB/s (1 MiB = 1,048,576 bytes); sizes are binary (K = KiB). Blank matrix cells were not measured.")
	kv("Timer", fmt.Sprintf("monotonic, %.0f ns resolution, %.0f ns per read; syscalls %s", r.Env.Timer.ResolutionNs, r.Env.Timer.OverheadNs, r.Env.Syscalls))
	if len(r.Findings) > 0 {
		row++
		s.set(row, 0, "Findings", stTitle)
		row++
		for _, f := range r.Findings {
			s.set(row, 0, f.Severity, stBold)
			s.set(row, 1, f.Title+" "+f.Detail, stWrap)
			row++
		}
	}
	for _, w := range r.Warnings {
		s.set(row, 0, "warning", stBold)
		s.set(row, 1, w, stWrap)
		row++
	}
	return s
}

func metricSheet(r *result.Result, m config.Metric, used map[string]bool) *xsheet {
	c := r.Config
	var files, recs []int64
	haveF, haveR := map[int64]bool{}, map[int64]bool{}
	for _, cl := range r.Cells {
		if cl.Metric == m.Key {
			haveF[cl.FileSize], haveR[cl.RecordSize] = true, true
		}
	}
	for _, f := range c.FileSizes {
		if haveF[f] {
			files = append(files, f)
		}
	}
	for _, rs := range c.RecordSizes {
		if haveR[rs] {
			recs = append(recs, rs)
		}
	}
	if len(files) == 0 {
		return nil
	}
	s := &xsheet{name: sheetName(m.Name, used), freeze: 3}
	s.widths = append(s.widths, 14)
	for range recs {
		s.widths = append(s.widths, 11)
	}
	s.set(1, 0, m.Name+" throughput, MiB/s", stTitle)
	s.set(2, 0, "Rows: file size. Columns: record size. Blank: not measured (auto mode skips small records above 16 MiB files).", stNote)
	s.set(3, 0, "File \\ record", stHeader)
	var cats []string
	for j, rs := range recs {
		cats = append(cats, units.Short(rs))
		s.set(3, j+1, units.Short(rs), stHeader)
	}
	ch := &xchart{kind: "surface", title: m.Name + " (MiB/s)", cats: cats,
		catRef: absRef(s.name, 3, 1, 3, len(recs)), catTitle: "Record size", serTitle: "File size", valTitle: "MiB/s"}
	for i, f := range files {
		row := 4 + i
		s.set(row, 0, units.Short(f), stBold)
		ser := xseries{name: units.Short(f), nameRef: absRef(s.name, row, 0, row, 0),
			valRef: absRef(s.name, row, 1, row, len(recs))}
		for j, rs := range recs {
			v := math.NaN()
			if cl := r.Lookup(m.Key, f, rs); cl != nil {
				v = cl.Throughput.Mean / float64(units.MiB)
				s.set(row, j+1, v, stNum1)
			}
			ser.vals = append(ser.vals, v)
		}
		ch.series = append(ch.series, ser)
	}
	last := 4 + len(files) - 1
	s.cond = fmt.Sprintf("B4:%s", ref(last, len(recs)))
	ch.fromRow, ch.fromCol = last+2, 0
	ch.toRow, ch.toCol = last+2+28, max(len(recs)+1, 10)
	s.chart = ch
	return s
}

func dataSheet(r *result.Result, used map[string]bool) *xsheet {
	s := &xsheet{name: sheetName("Data", used), freeze: 1,
		widths: []float64{14, 11, 11, 13, 13, 12, 12, 12, 12, 10, 10, 18}}
	hdr := []string{"Test", "File size", "Record size", "MiB/s", "Ops/s", "Elapsed ms", "p50 us", "p99 us", "p99.9 us", "CPU", "Runs", "Flags"}
	for j, h := range hdr {
		s.set(1, j, h, stHeader)
	}
	for i, cl := range r.Cells {
		row := i + 2
		name := cl.Metric
		if m, ok := config.MetricByKey(cl.Metric); ok {
			name = m.Name
		}
		s.set(row, 0, name, stNormal)
		s.set(row, 1, units.Short(cl.FileSize), stNormal)
		s.set(row, 2, units.Short(cl.RecordSize), stNormal)
		s.set(row, 3, cl.Throughput.Mean/float64(units.MiB), stNum1)
		s.set(row, 4, cl.OpsPerSec.Mean, stNum0)
		s.set(row, 5, cl.ElapsedNs.Mean/1e6, stNum1)
		if l := cl.Latency; l != nil {
			s.set(row, 6, l.P50/1e3, stNum1)
			s.set(row, 7, l.P99/1e3, stNum1)
			s.set(row, 8, l.P999/1e3, stNum1)
		}
		if cl.CPUUtil != nil {
			s.set(row, 9, cl.CPUUtil.Mean, stPct)
		}
		s.set(row, 10, int64(cl.Throughput.N), stNormal)
		s.set(row, 11, strings.Join(cl.Flags, " "), stNormal)
	}
	return s
}

func throughputSheet(r *result.Result, used map[string]bool) *xsheet {
	s := &xsheet{name: sheetName("Throughput", used), widths: []float64{22}}
	var counts []int
	seen := map[int]bool{}
	for _, t := range r.Throughput {
		if !seen[t.Workers] {
			seen[t.Workers] = true
			counts = append(counts, t.Workers)
		}
	}
	s.set(1, 0, "Aggregate throughput (children see), MiB/s", stTitle)
	s.set(2, 0, "Rows: test. Columns: number of threads.", stNote)
	s.set(3, 0, "Test \\ threads", stHeader)
	var cats []string
	for j, n := range counts {
		s.widths = append(s.widths, 11)
		cats = append(cats, strconv.Itoa(n))
		s.set(3, j+1, int64(n), stHeader)
	}
	ch := &xchart{kind: "line", title: "Aggregate throughput by thread count (MiB/s)", cats: cats,
		catRef: absRef(s.name, 3, 1, 3, len(counts)), catTitle: "Threads", valTitle: "MiB/s"}
	row := 4
	for _, key := range config.ThroughputOrder {
		m, _ := config.MetricByKey(key)
		vals := make([]float64, len(counts))
		any := false
		for j, n := range counts {
			vals[j] = math.NaN()
			for _, t := range r.Throughput {
				if t.Metric == key && t.Workers == n {
					vals[j] = t.ChildrenBps / float64(units.MiB)
					any = true
				}
			}
		}
		if !any {
			continue
		}
		s.set(row, 0, m.Name, stBold)
		for j, v := range vals {
			if !math.IsNaN(v) {
				s.set(row, j+1, v, stNum1)
			}
		}
		ch.series = append(ch.series, xseries{name: m.Name, nameRef: absRef(s.name, row, 0, row, 0),
			valRef: absRef(s.name, row, 1, row, len(counts)), vals: vals})
		row++
	}
	// Parent-sees and per-worker detail below.
	row += 1
	s.set(row, 0, "Per test at each thread count", stTitle)
	row++
	hdr := []string{"Test", "Threads", "Children MiB/s", "Parent MiB/s", "Min MiB/s", "Max MiB/s", "Min xfer MiB", "Warnings"}
	for j, h := range hdr {
		s.set(row, j, h, stHeader)
	}
	for len(s.widths) < len(hdr) {
		s.widths = append(s.widths, 13)
	}
	row++
	for _, t := range r.Throughput {
		m, _ := config.MetricByKey(t.Metric)
		s.set(row, 0, m.Name, stNormal)
		s.set(row, 1, int64(t.Workers), stNormal)
		s.set(row, 2, t.ChildrenBps/float64(units.MiB), stNum1)
		s.set(row, 3, t.ParentBps/float64(units.MiB), stNum1)
		s.set(row, 4, t.MinBps/float64(units.MiB), stNum1)
		s.set(row, 5, t.MaxBps/float64(units.MiB), stNum1)
		s.set(row, 6, float64(t.MinXferBytes)/float64(units.MiB), stNum1)
		s.set(row, 7, strings.Join(t.Warnings, " "), stNormal)
		row++
	}
	if len(counts) >= 2 {
		ch.fromRow, ch.fromCol, ch.toRow, ch.toCol = row+1, 0, row+26, 9
		s.chart = ch
	}
	return s
}

// ---- package writer ----

const (
	nsMain  = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	nsR     = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	nsRel   = "http://schemas.openxmlformats.org/package/2006/relationships"
	nsC     = "http://schemas.openxmlformats.org/drawingml/2006/chart"
	nsA     = "http://schemas.openxmlformats.org/drawingml/2006/main"
	nsXdr   = "http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing"
	relBase = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
	xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
)

func writePackage(path string, sheets []*xsheet, r *result.Result) error {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	put := func(name, body string) error {
		w, err := z.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(xmlHead + body))
		return err
	}
	var ct strings.Builder
	ct.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	ct.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	ct.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	ct.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	ct.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>`)
	nchart := 0
	for i, s := range sheets {
		fmt.Fprintf(&ct, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1)
		if s.chart != nil {
			nchart++
			fmt.Fprintf(&ct, `<Override PartName="/xl/drawings/drawing%d.xml" ContentType="application/vnd.openxmlformats-officedocument.drawing+xml"/>`, nchart)
			fmt.Fprintf(&ct, `<Override PartName="/xl/charts/chart%d.xml" ContentType="application/vnd.openxmlformats-officedocument.drawingml.chart+xml"/>`, nchart)
		}
	}
	ct.WriteString(`</Types>`)
	if err := put("[Content_Types].xml", ct.String()); err != nil {
		return err
	}
	put("_rels/.rels", `<Relationships xmlns="`+nsRel+`">`+
		`<Relationship Id="rId1" Type="`+relBase+`officeDocument" Target="xl/workbook.xml"/>`+
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>`+
		`<Relationship Id="rId3" Type="`+relBase+`extended-properties" Target="docProps/app.xml"/>`+
		`</Relationships>`)
	title := "achilles results"
	if r.Label != "" {
		title += ": " + r.Label
	}
	put("docProps/core.xml", `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">`+
		`<dc:title>`+esc(title)+`</dc:title><dc:creator>achilles</dc:creator>`+
		`<dcterms:created xsi:type="dcterms:W3CDTF">`+r.Started.UTC().Format(time.RFC3339)+`</dcterms:created>`+
		`</cp:coreProperties>`)
	put("docProps/app.xml", `<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"><Application>achilles</Application></Properties>`)

	var wb, wbr strings.Builder
	wb.WriteString(`<workbook xmlns="` + nsMain + `" xmlns:r="` + nsR + `"><bookViews><workbookView/></bookViews><sheets>`)
	wbr.WriteString(`<Relationships xmlns="` + nsRel + `">`)
	for i, s := range sheets {
		fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, esc(s.name), i+1, i+1)
		fmt.Fprintf(&wbr, `<Relationship Id="rId%d" Type="%sworksheet" Target="worksheets/sheet%d.xml"/>`, i+1, relBase, i+1)
	}
	wb.WriteString(`</sheets></workbook>`)
	fmt.Fprintf(&wbr, `<Relationship Id="rId%d" Type="%sstyles" Target="styles.xml"/></Relationships>`, len(sheets)+1, relBase)
	put("xl/workbook.xml", wb.String())
	put("xl/_rels/workbook.xml.rels", wbr.String())
	put("xl/styles.xml", stylesXML)

	nchart = 0
	for i, s := range sheets {
		drawingID := 0
		if s.chart != nil {
			nchart++
			drawingID = nchart
			put(fmt.Sprintf("xl/worksheets/_rels/sheet%d.xml.rels", i+1), `<Relationships xmlns="`+nsRel+`">`+
				fmt.Sprintf(`<Relationship Id="rId1" Type="%sdrawing" Target="../drawings/drawing%d.xml"/>`, relBase, drawingID)+`</Relationships>`)
			put(fmt.Sprintf("xl/drawings/drawing%d.xml", drawingID), drawingXML(s.chart))
			put(fmt.Sprintf("xl/drawings/_rels/drawing%d.xml.rels", drawingID), `<Relationships xmlns="`+nsRel+`">`+
				fmt.Sprintf(`<Relationship Id="rId1" Type="%schart" Target="../charts/chart%d.xml"/>`, relBase, drawingID)+`</Relationships>`)
			put(fmt.Sprintf("xl/charts/chart%d.xml", drawingID), chartXML(s.chart))
		}
		if err := put(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), sheetXML(s, drawingID > 0)); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func sheetXML(s *xsheet, hasDrawing bool) string {
	var b strings.Builder
	b.WriteString(`<worksheet xmlns="` + nsMain + `" xmlns:r="` + nsR + `">`)
	if s.freeze > 0 {
		fmt.Fprintf(&b, `<sheetViews><sheetView workbookViewId="0"><pane ySplit="%d" topLeftCell="A%d" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`, s.freeze, s.freeze+1)
	} else {
		b.WriteString(`<sheetViews><sheetView workbookViewId="0"/></sheetViews>`)
	}
	b.WriteString(`<sheetFormatPr defaultRowHeight="15"/>`)
	if len(s.widths) > 0 {
		b.WriteString(`<cols>`)
		for i, w := range s.widths {
			fmt.Fprintf(&b, `<col min="%d" max="%d" width="%s" customWidth="1"/>`, i+1, i+1, num(w))
		}
		b.WriteString(`</cols>`)
	}
	b.WriteString(`<sheetData>`)
	maxRow := 0
	for r := range s.rows {
		maxRow = max(maxRow, r)
	}
	for r := 1; r <= maxRow; r++ {
		cells, ok := s.rows[r]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, `<row r="%d">`, r)
		for c, cl := range cells {
			if cl.v == nil {
				continue
			}
			rf := ref(r, c)
			switch v := cl.v.(type) {
			case string:
				fmt.Fprintf(&b, `<c r="%s" s="%d" t="inlineStr"><is><t>%s</t></is></c>`, rf, cl.style, esc(v))
			case float64:
				if math.IsNaN(v) || math.IsInf(v, 0) {
					continue
				}
				fmt.Fprintf(&b, `<c r="%s" s="%d"><v>%s</v></c>`, rf, cl.style, num(v))
			case int64:
				fmt.Fprintf(&b, `<c r="%s" s="%d"><v>%d</v></c>`, rf, cl.style, v)
			}
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)
	if s.cond != "" {
		// A light-to-mid blue scale keeps black numbers readable on every cell.
		fmt.Fprintf(&b, `<conditionalFormatting sqref="%s"><cfRule type="colorScale" priority="1"><colorScale>`+
			`<cfvo type="min"/><cfvo type="percentile" val="50"/><cfvo type="max"/>`+
			`<color rgb="FFF4F6F8"/><color rgb="FFB9D6EA"/><color rgb="FF5B9BD0"/></colorScale></cfRule></conditionalFormatting>`, s.cond)
	}
	b.WriteString(`<pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/>`)
	if hasDrawing {
		b.WriteString(`<drawing r:id="rId1"/>`)
	}
	b.WriteString(`</worksheet>`)
	return b.String()
}

func drawingXML(c *xchart) string {
	return `<xdr:wsDr xmlns:xdr="` + nsXdr + `" xmlns:a="` + nsA + `">` +
		`<xdr:twoCellAnchor editAs="oneCell">` +
		fmt.Sprintf(`<xdr:from><xdr:col>%d</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>%d</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from>`, c.fromCol, c.fromRow) +
		fmt.Sprintf(`<xdr:to><xdr:col>%d</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>%d</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to>`, c.toCol, c.toRow) +
		`<xdr:graphicFrame macro=""><xdr:nvGraphicFramePr><xdr:cNvPr id="2" name="Chart 1"/><xdr:cNvGraphicFramePr/></xdr:nvGraphicFramePr>` +
		`<xdr:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/></xdr:xfrm>` +
		`<a:graphic><a:graphicData uri="` + nsC + `"><c:chart xmlns:c="` + nsC + `" xmlns:r="` + nsR + `" r:id="rId1"/></a:graphicData></a:graphic>` +
		`</xdr:graphicFrame><xdr:clientData/></xdr:twoCellAnchor></xdr:wsDr>`
}

func richTitle(t string, size int) string {
	return `<c:title><c:tx><c:rich><a:bodyPr/><a:lstStyle/><a:p><a:pPr><a:defRPr sz="` + strconv.Itoa(size) + `" b="1"/></a:pPr>` +
		`<a:r><a:rPr lang="en-US" sz="` + strconv.Itoa(size) + `" b="1"/><a:t>` + esc(t) + `</a:t></a:r></a:p></c:rich></c:tx><c:overlay val="0"/></c:title>`
}

func strCache(vals []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<c:strCache><c:ptCount val="%d"/>`, len(vals))
	for i, v := range vals {
		fmt.Fprintf(&b, `<c:pt idx="%d"><c:v>%s</c:v></c:pt>`, i, esc(v))
	}
	b.WriteString(`</c:strCache>`)
	return b.String()
}

func numCache(vals []float64) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<c:numCache><c:formatCode>General</c:formatCode><c:ptCount val="%d"/>`, len(vals))
	for i, v := range vals {
		if !math.IsNaN(v) {
			fmt.Fprintf(&b, `<c:pt idx="%d"><c:v>%s</c:v></c:pt>`, i, num(v))
		}
	}
	b.WriteString(`</c:numCache>`)
	return b.String()
}

func chartXML(c *xchart) string {
	var b strings.Builder
	b.WriteString(`<c:chartSpace xmlns:c="` + nsC + `" xmlns:a="` + nsA + `" xmlns:r="` + nsR + `">`)
	b.WriteString(`<c:roundedCorners val="0"/><c:chart>`)
	b.WriteString(richTitle(c.title, 1200))
	b.WriteString(`<c:autoTitleDeleted val="0"/>`)
	if c.kind == "surface" {
		b.WriteString(`<c:view3D><c:rotX val="20"/><c:rotY val="30"/><c:rAngAx val="0"/><c:perspective val="20"/></c:view3D>`)
		b.WriteString(`<c:floor><c:thickness val="0"/></c:floor><c:sideWall><c:thickness val="0"/></c:sideWall><c:backWall><c:thickness val="0"/></c:backWall>`)
	}
	b.WriteString(`<c:plotArea><c:layout/>`)
	switch c.kind {
	case "surface":
		b.WriteString(`<c:surface3DChart><c:wireframe val="0"/>`)
	default:
		b.WriteString(`<c:lineChart><c:grouping val="standard"/><c:varyColors val="0"/>`)
	}
	for i, s := range c.series {
		fmt.Fprintf(&b, `<c:ser><c:idx val="%d"/><c:order val="%d"/>`, i, i)
		b.WriteString(`<c:tx><c:strRef><c:f>` + esc(s.nameRef) + `</c:f>` + strCache([]string{s.name}) + `</c:strRef></c:tx>`)
		if c.kind == "line" {
			b.WriteString(`<c:marker><c:symbol val="circle"/><c:size val="5"/></c:marker>`)
		}
		b.WriteString(`<c:cat><c:strRef><c:f>` + esc(c.catRef) + `</c:f>` + strCache(c.cats) + `</c:strRef></c:cat>`)
		b.WriteString(`<c:val><c:numRef><c:f>` + esc(s.valRef) + `</c:f>` + numCache(s.vals) + `</c:numRef></c:val>`)
		if c.kind == "line" {
			b.WriteString(`<c:smooth val="0"/>`)
		}
		b.WriteString(`</c:ser>`)
	}
	switch c.kind {
	case "surface":
		b.WriteString(`<c:bandFmts/><c:axId val="101"/><c:axId val="102"/><c:axId val="103"/></c:surface3DChart>`)
	default:
		b.WriteString(`<c:marker val="1"/><c:axId val="101"/><c:axId val="102"/></c:lineChart>`)
	}
	axTitle := func(t string) string {
		if t == "" {
			return ""
		}
		return `<c:title><c:tx><c:rich><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="900"/><a:t>` + esc(t) + `</a:t></a:r></a:p></c:rich></c:tx><c:overlay val="0"/></c:title>`
	}
	// Category axis: record size (surface) or threads (line).
	b.WriteString(`<c:catAx><c:axId val="101"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="b"/>` +
		axTitle(c.catTitle) + `<c:numFmt formatCode="General" sourceLinked="0"/><c:majorTickMark val="out"/><c:minorTickMark val="none"/><c:tickLblPos val="nextTo"/>` +
		`<c:crossAx val="102"/><c:crosses val="autoZero"/><c:auto val="1"/><c:lblAlgn val="ctr"/><c:lblOffset val="100"/><c:noMultiLvlLbl val="0"/></c:catAx>`)
	b.WriteString(`<c:valAx><c:axId val="102"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="l"/><c:majorGridlines/>` +
		axTitle(c.valTitle) + `<c:numFmt formatCode="#,##0" sourceLinked="0"/><c:majorTickMark val="out"/><c:minorTickMark val="none"/><c:tickLblPos val="nextTo"/>` +
		`<c:crossAx val="101"/><c:crosses val="autoZero"/><c:crossBetween val="midCat"/></c:valAx>`)
	if c.kind == "surface" {
		b.WriteString(`<c:serAx><c:axId val="103"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="b"/>` +
			axTitle(c.serTitle) + `<c:majorTickMark val="out"/><c:minorTickMark val="none"/><c:tickLblPos val="nextTo"/>` +
			`<c:crossAx val="102"/><c:crosses val="autoZero"/></c:serAx>`)
	}
	b.WriteString(`</c:plotArea>`)
	if c.kind == "line" {
		b.WriteString(`<c:legend><c:legendPos val="r"/><c:overlay val="0"/></c:legend>`)
	} else {
		b.WriteString(`<c:legend><c:legendPos val="r"/><c:overlay val="0"/></c:legend>`)
	}
	b.WriteString(`<c:plotVisOnly val="1"/><c:dispBlanksAs val="gap"/></c:chart></c:chartSpace>`)
	return b.String()
}

const stylesXML = `<styleSheet xmlns="` + nsMain + `">` +
	`<numFmts count="2"><numFmt numFmtId="164" formatCode="#,##0.0"/><numFmt numFmtId="165" formatCode="0.0%"/></numFmts>` +
	`<fonts count="4">` +
	`<font><sz val="10"/><name val="Arial"/><family val="2"/></font>` +
	`<font><b/><sz val="10"/><name val="Arial"/><family val="2"/></font>` +
	`<font><b/><sz val="14"/><name val="Arial"/><family val="2"/></font>` +
	`<font><i/><sz val="9"/><color rgb="FF56687A"/><name val="Arial"/><family val="2"/></font>` +
	`</fonts>` +
	`<fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill>` +
	`<fill><patternFill patternType="solid"><fgColor rgb="FFE6EBEF"/><bgColor indexed="64"/></patternFill></fill></fills>` +
	`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
	`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
	`<cellXfs count="9">` +
	`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>` +
	`<xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/>` +
	`<xf numFmtId="164" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
	`<xf numFmtId="0" fontId="2" fillId="0" borderId="0" xfId="0" applyFont="1"/>` +
	`<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment horizontal="center"/></xf>` +
	`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0" applyAlignment="1"><alignment wrapText="1" vertical="top"/></xf>` +
	`<xf numFmtId="165" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
	`<xf numFmtId="0" fontId="3" fillId="0" borderId="0" xfId="0" applyFont="1"/>` +
	`<xf numFmtId="3" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
	`</cellXfs>` +
	`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>` +
	`</styleSheet>`
