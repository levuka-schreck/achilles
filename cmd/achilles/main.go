// Command achilles is a filesystem benchmark derived from iozone 3.397,
// with modern methodology, reporting and cluster support.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"syscall"

	"achilles/internal/analysis"
	"achilles/internal/bench"
	"achilles/internal/cli"
	"achilles/internal/compare"
	"achilles/internal/config"
	"achilles/internal/report"
	"achilles/internal/result"
	"achilles/internal/sysinfo"
	"achilles/internal/units"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "1.0.0"

func main() { os.Exit(run(os.Args[1:])) }

func tool() result.Tool {
	return result.Tool{Name: "achilles", Version: version, Upstream: "iozone 3.397",
		GoVersion: runtime.Version(), Platform: report.Platform()}
}

func fail(code int, format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "achilles: "+format+"\n", a...)
	return code
}

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "report":
			return cmdReport(args[1:])
		case "compare":
			return cmdCompare(args[1:])
		case "sysinfo":
			return cmdSysinfo(args[1:])
		case "agent":
			return cmdAgent(args[1:])
		case "version":
			fmt.Printf("achilles %s (derived from iozone 3.397), %s %s\n", version, runtime.Version(), report.Platform())
			return 0
		case "help":
			fmt.Print(cli.Usage)
			return 0
		case "run":
			args = args[1:]
		}
	}
	cfg, err := cli.Parse(args)
	switch {
	case errors.Is(err, cli.ErrHelp):
		fmt.Print(cli.Usage)
		return 0
	case errors.Is(err, cli.ErrVersion):
		fmt.Printf("achilles %s (derived from iozone 3.397), %s %s\n", version, runtime.Version(), report.Platform())
		return 0
	case err != nil:
		return fail(2, "%v", err)
	}
	if pf := os.Getenv("ACHILLES_CPUPROFILE"); pf != "" { // development aid
		if f, err := os.Create(pf); err == nil {
			pprof.StartCPUProfile(f)
			defer pprof.StopCPUProfile()
		}
	}
	if strings.HasSuffix(strings.ToLower(cfg.XLSXPath), ".xls") {
		fmt.Fprintf(os.Stderr, "Note: %s will be written as %sx; the legacy BIFF .xls format is not produced.\n", cfg.XLSXPath, cfg.XLSXPath)
		cfg.XLSXPath += "x"
	}

	// First Ctrl-C stops after the current operation and still writes the
	// report; a second one kills the process.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() { <-ctx.Done(); stop() }()

	var ev bench.Events = &report.Classic{W: os.Stdout, Cfg: cfg}
	if cfg.Quiet {
		ev = &report.Progress{W: os.Stderr, Cfg: cfg}
	}
	eng := &bench.Engine{Cfg: cfg, Ev: ev, Tool: tool(), Analyze: analysis.Analyze}
	if cfg.ClusterFile != "" {
		clusterLog := func(s string) { fmt.Fprintf(os.Stderr, "cluster: %s\n", s) }
		m, err := startCluster(cfg, clusterLog)
		if err != nil {
			return fail(1, "%v", err)
		}
		// Shut the agents down however this run ends, including Ctrl-C:
		// an abandoned agent keeps a node's test files and buffers alive.
		defer m.Close()
		go func() { <-ctx.Done(); m.Close() }()
		eng.Cluster = m
	}
	res, runErr := eng.Run(ctx)
	code := 0
	if runErr != nil {
		code = fail(1, "%v", runErr)
	}
	if res != nil && (len(res.Cells) > 0 || len(res.Throughput) > 0) {
		if err := writeOutputs(cfg, res); err != nil {
			code = fail(1, "%v", err)
		}
	}
	return code
}

func writeOutputs(cfg *config.Config, r *result.Result) error {
	var wrote []string
	if cfg.JSONPath != "" {
		if err := r.Save(cfg.JSONPath); err != nil {
			return err
		}
		wrote = append(wrote, cfg.JSONPath)
	}
	if cfg.HTMLPath != "" {
		if err := report.WriteHTML(cfg.HTMLPath, r); err != nil {
			return err
		}
		wrote = append(wrote, cfg.HTMLPath)
	}
	if cfg.CSVPath != "" {
		if err := report.WriteCSV(cfg.CSVPath, r); err != nil {
			return err
		}
		wrote = append(wrote, cfg.CSVPath)
	}
	if cfg.XLSXPath != "" {
		if err := report.WriteXLSX(cfg.XLSXPath, r); err != nil {
			return err
		}
		wrote = append(wrote, cfg.XLSXPath)
	}
	if len(wrote) > 0 {
		fmt.Fprintf(os.Stderr, "Wrote %s\n", strings.Join(wrote, ", "))
	} else if !cfg.Quiet {
		fmt.Fprintf(os.Stderr, "Tip: add --out NAME to save NAME.json and an interactive 3D report NAME.html\n")
	}
	return nil
}

// splitArgs separates positional arguments from --flag value pairs.
func splitArgs(args []string, valued map[string]bool) (pos []string, flags map[string]string, err error) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if valued[name] && !hasVal {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("--%s needs a value", name)
			}
			i++
			val = args[i]
		}
		if !hasVal && !valued[name] {
			val = "true"
		}
		flags[name] = val
	}
	return pos, flags, nil
}

func cmdReport(args []string) int {
	pos, fl, err := splitArgs(args, map[string]bool{"o": true, "html": true, "xlsx": true, "csv": true})
	if err != nil {
		return fail(2, "report: %v", err)
	}
	if len(pos) == 0 {
		return fail(2, "report: give one or more result JSON files (from --json or --out)")
	}
	var runs []*result.Result
	for _, p := range pos {
		r, err := result.Load(p)
		if err != nil {
			return fail(1, "%v", err)
		}
		r.Findings = analysis.Analyze(r) // current analysis, whatever version wrote the file
		runs = append(runs, r)
	}
	out := fl["o"]
	if out == "" {
		out = fl["html"]
	}
	if out == "" && fl["xlsx"] == "" && fl["csv"] == "" {
		out = "achilles-report.html"
	}
	var wrote []string
	if out != "" {
		if err := report.WriteHTML(out, runs...); err != nil {
			return fail(1, "%v", err)
		}
		wrote = append(wrote, out)
	}
	if x := fl["xlsx"]; x != "" {
		if err := report.WriteXLSX(x, runs[len(runs)-1]); err != nil {
			return fail(1, "%v", err)
		}
		wrote = append(wrote, x)
	}
	if c := fl["csv"]; c != "" {
		if err := report.WriteCSV(c, runs...); err != nil {
			return fail(1, "%v", err)
		}
		wrote = append(wrote, c)
	}
	fmt.Printf("Wrote %s\n", strings.Join(wrote, ", "))
	return 0
}

func cmdCompare(args []string) int {
	pos, fl, err := splitArgs(args, map[string]bool{"threshold": true, "html": true, "json": true})
	if err != nil {
		return fail(2, "compare: %v", err)
	}
	if len(pos) != 2 {
		return fail(2, "compare: usage: achilles compare BASE.json NEW.json [--threshold PCT] [--html FILE] [--json FILE] [--fail-on-regression]")
	}
	base, err := result.Load(pos[0])
	if err != nil {
		return fail(1, "%v", err)
	}
	cand, err := result.Load(pos[1])
	if err != nil {
		return fail(1, "%v", err)
	}
	th := 5.0
	if v := fl["threshold"]; v != "" {
		if th, err = strconv.ParseFloat(strings.TrimSuffix(v, "%"), 64); err != nil || th < 0 {
			return fail(2, "compare: --threshold wants a percentage")
		}
	}
	base.Findings, cand.Findings = analysis.Analyze(base), analysis.Analyze(cand)
	rep := compare.Compare(base, cand, th)
	rep.Text(os.Stdout)
	if h := fl["html"]; h != "" {
		if err := report.WriteHTML(h, base, cand); err != nil {
			return fail(1, "%v", err)
		}
		fmt.Printf("Wrote %s\n", h)
	}
	if j := fl["json"]; j != "" {
		b, _ := json.MarshalIndent(rep, "", " ")
		if err := os.WriteFile(j, append(b, '\n'), 0o644); err != nil {
			return fail(1, "%v", err)
		}
	}
	if fl["fail-on-regression"] != "" && rep.Regressions() > 0 {
		return 1
	}
	return 0
}

func cmdSysinfo(args []string) int {
	pos, fl, err := splitArgs(args, nil)
	if err != nil {
		return fail(2, "sysinfo: %v", err)
	}
	path := "."
	if len(pos) > 0 {
		path = pos[0]
	}
	h, t := sysinfo.Collect(path)
	if fl["json"] != "" {
		b, _ := json.MarshalIndent(map[string]any{"host": h, "target": t, "boundaries": h.Boundaries()}, "", " ")
		fmt.Println(string(b))
		return 0
	}
	fmt.Printf("Host        %s (%s, %s, %s)\n", h.Hostname, h.OS, h.Kernel, h.Arch)
	fmt.Printf("CPU         %s, %d logical CPUs", h.CPUModel, h.LogicalCPUs)
	if h.Hypervisor != "" {
		fmt.Printf(", virtualized (%s)", h.Hypervisor)
	}
	fmt.Println()
	for _, c := range h.Caches {
		fmt.Printf("Cache       L%d %-11s %s\n", c.Level, strings.ToLower(c.Type), units.Human(c.SizeBytes))
	}
	if h.MemTotal > 0 {
		fmt.Printf("Memory      %s total, %s available\n", units.Human(h.MemTotal), units.Human(h.MemAvailable))
	}
	if d := h.Dirty; d != nil {
		fmt.Printf("Dirty pages throttling starts near %s (dirty_ratio %d%%), background writeback near %s\n",
			units.Human(d.ThresholdBytes), d.Ratio, units.Human(d.BackgroundThresholdBytes))
	}
	target := fmt.Sprintf("%s: %s on %s", path, t.FSType, t.MountPoint)
	if t.MountOptions != "" {
		target += " (" + t.MountOptions + ")"
	}
	fmt.Printf("Target      %s\n", target)
	if d := t.Device; d != nil {
		parts := []string{strings.TrimSpace(d.Name + " " + d.Model)}
		if d.Rotational != nil {
			parts = append(parts, map[bool]string{true: "rotational", false: "non-rotational"}[*d.Rotational])
		}
		if d.Scheduler != "" {
			parts = append(parts, "scheduler "+d.Scheduler)
		}
		if d.LogicalBlockSize > 0 {
			parts = append(parts, fmt.Sprintf("logical block %d", d.LogicalBlockSize))
		}
		if d.ReadAheadKB > 0 {
			parts = append(parts, fmt.Sprintf("readahead %d KiB", d.ReadAheadKB))
		}
		fmt.Printf("Device      %s\n", strings.Join(parts, ", "))
		if len(d.Stack) > 0 {
			fmt.Printf("Stack       %s\n", strings.Join(d.Stack, " > "))
		}
	}
	fmt.Println("Boundaries drawn on reports:")
	for _, b := range h.Boundaries() {
		fmt.Printf("  %-12s %s\n", b.Name, units.Human(b.Bytes))
	}
	return 0
}
