package config

import (
	"reflect"
	"testing"
	"time"

	"achilles/internal/datagen"
)

// Every Config field must be either carried to agents in Portable or listed
// in masterOnly with a reason. A new field added to Config without being
// classified fails here, instead of silently not reaching cluster agents and
// making remote nodes run a subtly different test.
func TestPortableCoversConfig(t *testing.T) {
	portable := map[string]bool{}
	pt := reflect.TypeOf(Portable{})
	for i := 0; i < pt.NumField(); i++ {
		portable[pt.Field(i).Name] = true
	}
	ct := reflect.TypeOf(Config{})
	for i := 0; i < ct.NumField(); i++ {
		name := ct.Field(i).Name
		_, master := masterOnly[name]
		if !portable[name] && !master {
			t.Errorf("Config.%s is neither in Portable nor in masterOnly: "+
				"decide whether cluster agents need it", name)
		}
		if portable[name] && master {
			t.Errorf("Config.%s is in both Portable and masterOnly", name)
		}
	}
	for name := range masterOnly {
		if _, ok := ct.FieldByName(name); !ok {
			t.Errorf("masterOnly lists %q, which is not a Config field", name)
		}
	}
	for name := range portable {
		if _, ok := ct.FieldByName(name); !ok {
			t.Errorf("Portable has %q, which is not a Config field", name)
		}
	}
}

// A Config must survive the round trip to an agent unchanged in every field
// that decides what a worker does.
func TestPortableRoundTrip(t *testing.T) {
	c := Defaults()
	c.Mode = ModeThroughput
	c.FileSizes = []int64{1 << 20, 4 << 20}
	c.RecordSizes = []int64{64 << 10}
	c.Groups = []Group{0, 1, 2}
	c.Direct, c.IncludeFsync, c.Mmap, c.Verify = true, true, true, true
	c.Msync, c.Madvise, c.Stride = "sync", 2, 31
	c.MinThreads, c.MaxThreads, c.Threads = 4, 4, 4
	c.Stonewall, c.SeqMix, c.ConstantAggregate = true, true, true
	c.MixReadPct, c.PinCPU = 70, 3
	c.Compute, c.StartDelay, c.Rest = 5*time.Millisecond, time.Millisecond, 2*time.Second
	c.PatternName, c.Pattern = "classic", datagen.Spec{Kind: datagen.Classic}
	c.Seed, c.SeedSet, c.DataSeed = 42, true, 99
	c.File, c.Files = "/mnt/t/f", []string{"/mnt/t/a", "/mnt/t/b"}
	c.Label, c.CommandLine = "run-a", "achilles -t 4"

	got, err := FromPortable(c.ToPortable())
	if err != nil {
		t.Fatalf("FromPortable: %v", err)
	}
	pt := reflect.TypeOf(Portable{})
	cv, gv := reflect.ValueOf(*c), reflect.ValueOf(*got)
	for i := 0; i < pt.NumField(); i++ {
		name := pt.Field(i).Name
		want, have := cv.FieldByName(name).Interface(), gv.FieldByName(name).Interface()
		if !reflect.DeepEqual(want, have) {
			t.Errorf("%s: sent %v, agent got %v", name, want, have)
		}
	}
	if got.Pattern != c.Pattern {
		t.Errorf("Pattern: sent %v, agent rebuilt %v", c.Pattern, got.Pattern)
	}
}

func TestFromPortableRejectsUnusable(t *testing.T) {
	p := Defaults().ToPortable()
	p.FileSizes, p.RecordSizes = []int64{1 << 20}, []int64{4096}
	p.PatternName = "nonsense"
	if _, err := FromPortable(p); err == nil {
		t.Error("an unknown pattern from the master should be an error, not a silent default")
	}
	p.PatternName = "random"
	p.FileSizes = nil
	if _, err := FromPortable(p); err == nil {
		t.Error("missing file sizes should be an error")
	}
}
