package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"achilles/internal/config"
	"achilles/internal/datagen"
	"achilles/internal/units"
)

func TestClassicBundlingAndValues(t *testing.T) {
	c, err := Parse(strings.Fields("-Ra -n64k -g 4m -i 0 -i1 -e -c -+u -+x 4 -j 5 -J 2 -f /tmp/x"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.ExcelText || c.Mode != config.ModeAuto || !c.IncludeFsync || !c.IncludeClose || !c.CPUUtil {
		t.Fatalf("flags not applied: %+v", c)
	}
	if c.MinFile != 64*units.KiB || c.MaxFile != 4*units.MiB || c.Multiplier != 4 || c.Stride != 5 {
		t.Fatalf("values: min %d max %d mult %d stride %d", c.MinFile, c.MaxFile, c.Multiplier, c.Stride)
	}
	if c.Compute != 2*time.Millisecond || c.File != "/tmp/x" || len(c.Groups) != 2 {
		t.Fatalf("compute %v file %s groups %v", c.Compute, c.File, c.Groups)
	}
}

func TestBareNumbersAreKiB(t *testing.T) {
	c, err := Parse(strings.Fields("-s 512 -r 64"))
	if err != nil {
		t.Fatal(err)
	}
	if c.FileSizes[0] != 512*units.KiB || c.RecordSizes[0] != 64*units.KiB {
		t.Fatalf("sizes %v %v", c.FileSizes, c.RecordSizes)
	}
}

func TestThroughputFileList(t *testing.T) {
	c, err := Parse(strings.Fields("-t 3 -s 1m -F /a /b /c -i 0"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != config.ModeThroughput || len(c.Files) != 3 || c.Files[2] != "/c" || c.MaxThreads != 3 {
		t.Fatalf("mode %s files %v threads %d", c.Mode, c.Files, c.MaxThreads)
	}
}

func TestPlusOptions(t *testing.T) {
	for _, args := range []string{"-t 4 -+p 25", "-t 4 -+p25"} {
		c, err := Parse(strings.Fields(args))
		if err != nil || c.MixReadPct != 25 {
			t.Fatalf("%q: pct %d err %v", args, c.MixReadPct, err)
		}
	}
	c, err := Parse(strings.Fields("-+w 40"))
	if err != nil || c.Pattern != (datagen.Spec{Kind: datagen.Dedupe, Pct: 40}) {
		t.Fatalf("-+w: %+v %v", c.Pattern, err)
	}
}

func TestLongOptions(t *testing.T) {
	c, err := Parse(strings.Fields("-a --pattern=compress:30 --runs 3 --evict --out /tmp/r --min-duration=1ms --pool 4m"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Pattern.Kind != datagen.Compress || c.Pattern.Pct != 30 || c.Runs != 3 || !c.Evict {
		t.Fatalf("%+v", c)
	}
	if c.JSONPath != "/tmp/r.json" || c.HTMLPath != "/tmp/r.html" || c.MinReliable != time.Millisecond || c.Pool != 4*units.MiB {
		t.Fatalf("paths %s %s min %v pool %d", c.JSONPath, c.HTMLPath, c.MinReliable, c.Pool)
	}
}

func TestUnsupportedFlagsExplainThemselves(t *testing.T) {
	for _, args := range []string{"-H 4", "-+t", "-U /mnt", "-Z"} {
		_, err := Parse(strings.Fields(args))
		if err == nil || !strings.Contains(err.Error(), "not ported") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if _, err := Parse([]string{"-h"}); !errors.Is(err, ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	if _, err := Parse([]string{"--bogus"}); err == nil {
		t.Error("--bogus accepted")
	}
	// -+c and -+h started an iozone client; point people at the subcommand.
	_, err := Parse(strings.Fields("-+c master.example"))
	if err == nil || !strings.Contains(err.Error(), "achilles agent") {
		t.Errorf("-+c should point at the agent subcommand: %v", err)
	}
}

func TestClusterFlags(t *testing.T) {
	c, err := Parse(strings.Fields("-+m hosts.txt -+i 21000 -s 1m -r 64k -i 0"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ClusterFile != "hosts.txt" || c.ClusterPort != 21000 {
		t.Fatalf("cluster file %q port %d", c.ClusterFile, c.ClusterPort)
	}
	// -+m alone means throughput mode: a cluster always runs concurrently.
	if c.Mode != config.ModeThroughput {
		t.Fatalf("mode %v, want throughput", c.Mode)
	}
	c, err = Parse(strings.Fields("--cluster hosts.txt --cluster-port 21000 --cluster-host head01 " +
		"--cluster-no-launch --launcher rsh --cluster-timeout 90s -t 4 -s 1m -r 64k -i 0"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ClusterHost != "head01" || !c.ClusterNoLaunch || c.Launcher != "rsh" ||
		c.ClusterTimeout != 90*time.Second || c.MaxThreads != 4 {
		t.Fatalf("%+v", c)
	}
	if _, err := Parse(strings.Fields("-+m hosts.txt -a")); err == nil {
		t.Error("cluster mode with auto mode should be rejected")
	}
}
