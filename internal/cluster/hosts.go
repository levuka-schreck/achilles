package cluster

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// Entry is one line of the cluster file: one worker process on one node.
// Listing a host several times runs several workers there, which is how
// iozone's client_list worked and how the counts in -t N are reached.
type Entry struct {
	Host    string // may be user@host; passed to the launcher as-is
	WorkDir string // working directory on that node
	Exec    string // path to the achilles binary on that node
	File    string // optional explicit test file path
	Line    int    // line number in the cluster file, for error messages
}

// ParseHostsFile reads an iozone-compatible cluster file.
//
//	# comments start with a hash
//	host1  /mnt/test  /usr/local/bin/achilles
//	host1  /mnt/test  /usr/local/bin/achilles          # again: two workers on host1
//	host2  /mnt/test  /usr/local/bin/achilles  /mnt/test/f2
//
// Three fields are required; a fourth names the test file explicitly.
func ParseHostsFile(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cluster file: %w", err)
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for line := 1; sc.Scan(); line++ {
		e, ok, err := parseHostLine(sc.Text(), line)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if ok {
			out = append(out, e)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("cluster file: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no client entries (want lines of \"host workdir path-to-achilles\")", path)
	}
	return out, nil
}

func parseHostLine(s string, line int) (Entry, bool, error) {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return Entry{}, false, nil
	}
	if len(fields) < 3 || len(fields) > 4 {
		return Entry{}, false, fmt.Errorf("want 3 or 4 fields (host workdir exec [file]), found %d", len(fields))
	}
	e := Entry{Host: fields[0], WorkDir: fields[1], Exec: fields[2], Line: line}
	if len(fields) == 4 {
		e.File = fields[3]
	}
	return e, true, nil
}

// Names lists the distinct hosts, in first-seen order.
func Names(entries []Entry) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if !seen[e.Host] {
			seen[e.Host] = true
			out = append(out, e.Host)
		}
	}
	return out
}

// GroupByHost collects the entries for each host, in first-seen host order.
// One agent process is launched per group, running len(group) workers, which
// is cheaper than iozone's one-process-per-worker and keeps a node's workers
// on one barrier.
func GroupByHost(entries []Entry) [][]Entry {
	index := map[string]int{}
	var out [][]Entry
	for _, e := range entries {
		i, ok := index[e.Host]
		if !ok {
			i = len(out)
			index[e.Host] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], e)
	}
	return out
}
