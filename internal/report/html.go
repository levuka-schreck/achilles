package report

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"strings"

	"achilles/internal/result"
	"achilles/internal/units"
)

//go:embed assets/report.html
var reportTemplate string

// WriteHTML writes a self-contained interactive report. With more than one
// run the report opens with a run picker and compare view. The page makes
// no network requests, so it works on air-gapped lab machines.
func WriteHTML(path string, runs ...*result.Result) error {
	if len(runs) == 0 {
		return fmt.Errorf("no results to report")
	}
	payload := struct {
		Runs []*result.Result `json:"runs"`
	}{runs}
	// encoding/json escapes <, > and & so the payload cannot close the
	// script element it lives in.
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	page := strings.Replace(reportTemplate, "/*ACHILLES_DATA*/{}", string(data), 1)
	page = strings.Replace(page, "<!--ACHILLES_TITLE-->", html.EscapeString(Title(runs[0])), 1)
	return os.WriteFile(path, []byte(page), 0o644)
}

// Title names a run for headings and window titles.
func Title(r *result.Result) string {
	if r.Label != "" {
		return r.Label
	}
	t := r.Target.FSType
	if d := r.Target.Device; d != nil {
		t += " on " + d.Name
	}
	if t == "" {
		t = r.Host.Hostname
	}
	if len(r.Config.FileSizes) > 0 {
		fs := r.Config.FileSizes
		if len(fs) > 1 {
			t += fmt.Sprintf(", %s to %s files", units.Short(fs[0]), units.Short(fs[len(fs)-1]))
		} else {
			t += fmt.Sprintf(", %s files", units.Short(fs[0]))
		}
	}
	return t
}
