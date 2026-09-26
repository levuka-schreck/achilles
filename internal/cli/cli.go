// Package cli parses iozone's classic command line (getopt bundling,
// repeatable -s/-r/-i, -F lists, the -+X extended family) plus achilles's
// long options.
package cli

import (
	crand "crypto/rand"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"time"

	"achilles/internal/config"
	"achilles/internal/datagen"
	"achilles/internal/units"
)

// Flags with arguments in iozone's getopt string
// "ZQNIBDGCTOMREWovAxamwphcezKJ:j:k:V:r:t:s:f:F:d:l:u:U:S:L:H:+:P:i:b:X:Y:g:n:y:q:".
const argFlags = "JjkVrtsfFdluUSLH+PibXYgnyq"

// Why some flags are not ported. Each fails with this text instead of
// being silently ignored.
var unsupported = map[string]string{
	"H":  "POSIX async I/O (-H) is not ported; use -t N for concurrency, which drives the same queue depth through the kernel",
	"k":  "POSIX async I/O (-k) is not ported; use -t N for concurrency",
	"U":  "remount between tests (-U) is not ported; use --drop-caches (root) or --evict to start reads cold",
	"X":  "telemetry files (-X) are not ported",
	"Y":  "telemetry files (-Y) are not ported",
	"Z":  "mixing mmap and file I/O (-Z) is not ported",
	"+t": "network test mode (-+t) is not ported",
	"+H": "a separate PIT time server (-+H) is not needed: cluster mode measures each node's clock offset over the control connection and reports it",
	"+P": "a separate PIT time server (-+P) is not needed: cluster mode measures each node's clock offset over the control connection and reports it",
	"+X": "short-circuit mode (-+X) produces meaningless numbers by design and is not ported",
	"+K": "manual control of test 8 (-+K) is not ported",
	"+l": "record locking (-+l) is not ported; -W (whole-file locking) is",
	"+L": "record locking with a shared file (-+L) is not ported",
	"+V": "shared-file mode (-+V) is not ported",
	"+S": "dedupe seed groups (-+S) are not ported; use --pattern=dedupe:N",
	"+W": "dedupe seed offsets (-+W) are not ported",
	"+E": "read-only testing of an existing file (-+E) is not ported",
}

// Parse builds a finalized Config from command-line arguments (without the
// program name).
func Parse(args []string) (*config.Config, error) {
	c := config.Defaults()
	c.CommandLine = "achilles " + strings.Join(args, " ")
	p := &parser{args: args, c: c}
	if err := p.run(); err != nil {
		return nil, err
	}
	if err := c.Finalize(); err != nil {
		return nil, err
	}
	c.DataSeed = c.Seed
	if !c.SeedSet {
		// Fresh data every run so storage cannot dedupe run N against run
		// N-1; access order stays fixed (seed 0) for comparability.
		var b [8]byte
		crand.Read(b[:])
		c.DataSeed = binary.LittleEndian.Uint64(b[:])
	}
	return c, nil
}

// ErrHelp and ErrVersion ask the caller to print help or version.
var (
	ErrHelp    = fmt.Errorf("help requested")
	ErrVersion = fmt.Errorf("version requested")
)

type parser struct {
	args []string
	i    int
	c    *config.Config
}

func (p *parser) next(flag string) (string, error) {
	if p.i >= len(p.args) {
		return "", fmt.Errorf("-%s needs a value", flag)
	}
	v := p.args[p.i]
	p.i++
	return v, nil
}

func (p *parser) run() error {
	for p.i < len(p.args) {
		a := p.args[p.i]
		p.i++
		switch {
		case a == "--":
			if p.i < len(p.args) {
				return fmt.Errorf("unexpected argument %q", p.args[p.i])
			}
			return nil
		case strings.HasPrefix(a, "--"):
			if err := p.long(a[2:]); err != nil {
				return err
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if err := p.short(a[1:]); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected argument %q (options start with -)", a)
		}
	}
	return nil
}

func (p *parser) short(s string) error {
	for j := 0; j < len(s); j++ {
		ch := s[j]
		if strings.IndexByte(argFlags, ch) >= 0 {
			val := s[j+1:]
			if val == "" && ch != '+' {
				v, err := p.next(string(ch))
				if err != nil {
					return err
				}
				val = v
			}
			if ch == '+' {
				return p.plus(val)
			}
			return p.withArg(ch, val)
		}
		if err := p.flag(ch); err != nil {
			return err
		}
	}
	return nil
}

func size(flag, v string) (int64, error) {
	b, err := units.ParseSize(v, units.KiB)
	if err != nil {
		return 0, fmt.Errorf("-%s: %v", flag, err)
	}
	return b, nil
}

func atoi(flag, v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("-%s: %q is not a number", flag, v)
	}
	return n, nil
}

func (p *parser) flag(ch byte) error {
	c := p.c
	switch ch {
	case 'a':
		c.Mode = config.ModeAuto
	case 'A':
		c.Mode, c.RWOnly, c.NoCrossover = config.ModeAuto, true, true
	case 'z':
		c.NoCrossover = true
	case 'B':
		c.Mmap = true
	case 'c':
		c.IncludeClose = true
	case 'C':
		c.ShowChildBytes = true
	case 'D':
		c.Msync = "async"
	case 'G':
		c.Msync = "sync"
	case 'e':
		c.IncludeFsync = true
	case 'E':
		c.Extension = true
	case 'h':
		return ErrHelp
	case 'v':
		return ErrVersion
	case 'I':
		c.Direct = true
	case 'K':
		c.Jitter = true
	case 'm':
		// iozone rotated through several buffers; the default random pattern
		// already serves every record from a different pool offset.
	case 'M':
		c.ShowUname = true
	case 'N':
		c.Units = "usop"
	case 'O':
		c.Units = "ops"
	case 'o':
		c.OSync = true
	case 'p':
		c.Purge = true
	case 'Q':
		c.OffsetLatency = true
	case 'R':
		c.ExcelText = true
	case 'T':
		// Workers are always threads (goroutines locked to OS threads).
	case 'w':
		c.KeepFiles = true
	case 'W':
		c.FileLock = true
	case 'x':
		c.Stonewall = false
	case 'Z':
		return fmt.Errorf("%s", unsupported["Z"])
	default:
		return fmt.Errorf("unknown option -%c (try -h)", ch)
	}
	return nil
}

func (p *parser) withArg(ch byte, v string) error {
	c := p.c
	f := string(ch)
	var err error
	switch ch {
	case 's':
		var b int64
		if b, err = size(f, v); err == nil {
			c.SList = append(c.SList, b)
		}
	case 'r':
		var b int64
		if b, err = size(f, v); err == nil {
			c.RList = append(c.RList, b)
		}
	case 'n':
		c.MinFile, err = size(f, v)
		c.Mode = config.ModeAuto
	case 'g':
		c.MaxFile, err = size(f, v)
		c.Mode = config.ModeAuto
	case 'y':
		c.MinRec, err = size(f, v)
		c.SetMinRec, c.Mode = true, config.ModeAuto
	case 'q':
		c.MaxRec, err = size(f, v)
		c.SetMaxRec, c.Mode = true, config.ModeAuto
	case 'i':
		var n int
		if n, err = atoi(f, v); err == nil {
			c.Groups = append(c.Groups, config.Group(n))
		}
	case 't':
		c.Threads, err = atoi(f, v)
	case 'l':
		c.MinThreads, err = atoi(f, v)
	case 'u':
		c.MaxThreads, err = atoi(f, v)
	case 'f':
		c.File = v
	case 'F':
		c.Files = append(c.Files, v)
		for p.i < len(p.args) && !strings.HasPrefix(p.args[p.i], "-") {
			c.Files = append(c.Files, p.args[p.i])
			p.i++
		}
	case 'j':
		var n int
		n, err = atoi(f, v)
		c.Stride = int64(n)
	case 'J':
		var n int
		n, err = atoi(f, v)
		c.Compute = time.Duration(n) * time.Millisecond
	case 'd':
		var n int
		n, err = atoi(f, v)
		c.StartDelay = time.Duration(n) * time.Microsecond
	case 'S':
		c.CacheSize, err = size(f, v)
	case 'L':
		var n int
		n, err = atoi(f, v)
		c.CacheLine = int64(n)
	case 'P':
		c.PinCPU, err = atoi(f, v)
	case 'V':
		c.Verify = true // the pattern value is superseded by --pattern
	case 'b':
		c.XLSXPath = v
		c.ExcelText = true
	case 'H', 'k', 'U', 'X', 'Y':
		return fmt.Errorf("%s", unsupported[f])
	}
	return err
}

func (p *parser) plus(v string) error {
	if v == "" {
		var err error
		if v, err = p.next("+"); err != nil {
			return err
		}
	}
	c := p.c
	opt, inline := v[:1], v[1:]
	val := func() (string, error) {
		if inline != "" {
			return inline, nil
		}
		return p.next("+" + opt)
	}
	num := func() (int, error) {
		s, err := val()
		if err != nil {
			return 0, err
		}
		return atoi("+"+opt, s)
	}
	var err error
	switch opt {
	case "u":
		c.CPUUtil = true
	case "n":
		c.NoRetest = true
	case "x":
		var n int
		n, err = num()
		c.Multiplier = int64(n)
	case "p":
		c.MixReadPct, err = num()
	case "r":
		c.ORSync = true
	case "k":
		c.ConstantAggregate = true
	case "q":
		var n int
		n, err = num()
		c.Rest = time.Duration(n) * time.Second
	case "B":
		c.SeqMix = true
	case "D":
		c.ODSync = true
	case "A":
		var n int
		if n, err = num(); err == nil {
			if n < 0 || n > 4 {
				return fmt.Errorf("-+A: advice must be 0-4")
			}
			c.Madvise = n + 1
		}
	case "N":
		c.NoTruncate = true
	case "d":
		c.Verify = true
	case "z":
		c.Latency = true
	case "w", "y", "C":
		var n int
		if n, err = num(); err == nil {
			c.Pattern = datagen.Spec{Kind: datagen.Dedupe, Pct: n}
		}
	case "Z":
		c.Pattern = datagen.Spec{Kind: datagen.Classic}
	case "m":
		c.ClusterFile, err = val()
	case "i":
		c.ClusterPort, err = num()
	case "c", "h":
		// iozone spawned clients with "-+c master"; achilles agents are
		// started with a subcommand so they can be run by hand too.
		var host string
		if host, err = val(); err == nil {
			err = fmt.Errorf("-+%s is how iozone started a cluster client; run \"achilles agent --master %s:PORT\" instead, or let the master launch it with -+m", opt, host)
		}
	case "s":
		// iozone's silent client mode: the agent has no console output to
		// silence, so accept and ignore it for old scripts.
	default:
		if why, ok := unsupported["+"+opt]; ok {
			return fmt.Errorf("%s", why)
		}
		return fmt.Errorf("unknown option -+%s (try -h)", opt)
	}
	return err
}

// Long options. Values may be given as --name=value or --name value.
func (p *parser) long(s string) error {
	name, val, hasVal := strings.Cut(s, "=")
	c := p.c
	need := func() (string, error) {
		if hasVal {
			return val, nil
		}
		return p.next("-" + name)
	}
	boolVal := func() (bool, error) {
		if !hasVal {
			return true, nil
		}
		b, err := strconv.ParseBool(val)
		if err != nil {
			return false, fmt.Errorf("--%s: want true or false", name)
		}
		return b, nil
	}
	var err error
	switch name {
	case "help":
		return ErrHelp
	case "version":
		return ErrVersion
	case "pattern":
		var v string
		if v, err = need(); err == nil {
			c.Pattern, err = datagen.ParseSpec(v)
		}
	case "pool":
		var v string
		if v, err = need(); err == nil {
			c.Pool, err = units.ParseSize(v, units.KiB)
		}
	case "runs":
		var v string
		if v, err = need(); err == nil {
			c.Runs, err = atoi("-runs", v)
		}
	case "evict":
		c.Evict, err = boolVal()
	case "drop-caches":
		c.DropCaches, err = boolVal()
	case "latency":
		c.Latency, err = boolVal()
	case "no-latency":
		c.Latency = false
	case "histograms":
		c.Histograms, err = boolVal()
	case "verify":
		c.Verify, err = boolVal()
	case "min-duration":
		var v string
		if v, err = need(); err == nil {
			c.MinReliable, err = time.ParseDuration(v)
		}
	case "json":
		c.JSONPath, err = need()
	case "html":
		c.HTMLPath, err = need()
	case "csv":
		c.CSVPath, err = need()
	case "xlsx":
		c.XLSXPath, err = need()
	case "out":
		var v string
		if v, err = need(); err == nil {
			v = strings.TrimSuffix(v, ".json")
			c.JSONPath, c.HTMLPath = v+".json", v+".html"
		}
	case "label":
		c.Label, err = need()
	case "trace":
		c.TraceDir, err = need()
	case "seed":
		var v string
		if v, err = need(); err == nil {
			c.Seed, err = strconv.ParseUint(v, 0, 64)
			c.SeedSet = true
		}
	case "quiet":
		c.Quiet, err = boolVal()
	case "cluster":
		c.ClusterFile, err = need()
	case "cluster-port":
		var v string
		if v, err = need(); err == nil {
			c.ClusterPort, err = atoi("-cluster-port", v)
		}
	case "cluster-host":
		c.ClusterHost, err = need()
	case "cluster-bind":
		c.ClusterBind, err = need()
	case "cluster-no-launch":
		c.ClusterNoLaunch, err = boolVal()
	case "cluster-timeout":
		var v string
		if v, err = need(); err == nil {
			c.ClusterTimeout, err = time.ParseDuration(v)
		}
	case "launcher":
		c.Launcher, err = need()
	default:
		return fmt.Errorf("unknown option --%s (try --help)", name)
	}
	if err != nil {
		return fmt.Errorf("--%s: %w", name, err)
	}
	return nil
}
