package main

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"achilles/internal/cluster"
	"achilles/internal/config"
)

const agentUsage = `achilles agent: run benchmark workers on behalf of a cluster master.

An agent is started automatically by the master over ssh when you run a
cluster test with -+m. Start one by hand when the master cannot ssh to this
node (a firewall, no keys, Windows), with the exact command the master prints
when it is run with --cluster-no-launch.

Usage:
  achilles agent --master HOST:PORT [--token TOKEN] [--tag N] [--workdir DIR] [-v]

  --master HOST:PORT  the master's control address (required)
  --token TOKEN       the run token the master issued
  --tag N             which line group of the cluster file this agent is
  --workdir DIR       where to write test files, if the master does not say
  -v, --verbose       log progress to stderr

The agent connects out to the master, so this node needs no open port. It
exits when the run finishes.
`

// cmdAgent is the worker side of a cluster run.
func cmdAgent(args []string) int {
	a := &cluster.Agent{Version: version}
	verbose := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := strings.Cut(arg, "=")
		need := func() (string, bool) {
			if hasInline {
				return inline, true
			}
			if i+1 >= len(args) {
				fail(2, "agent: %s needs a value", name)
				return "", false
			}
			i++
			return args[i], true
		}
		var ok bool
		var v string
		switch name {
		case "--master", "-m":
			if v, ok = need(); !ok {
				return 2
			}
			a.Master = v
		case "--token":
			if v, ok = need(); !ok {
				return 2
			}
			a.Token = v
		case "--tag", "--node":
			if v, ok = need(); !ok {
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return fail(2, "agent: %s wants a node number, got %q", name, v)
			}
			a.NodeIndex = n
		case "--workdir", "-C":
			if v, ok = need(); !ok {
				return 2
			}
			a.WorkDir = v
		case "-v", "--verbose":
			verbose = true
		case "-h", "--help":
			fmt.Print(agentUsage)
			return 0
		default:
			return fail(2, "agent: unknown option %s (try 'achilles agent --help')", arg)
		}
	}
	if a.Master == "" {
		fmt.Fprint(os.Stderr, agentUsage)
		return fail(2, "agent: --master is required")
	}
	if !strings.Contains(a.Master, ":") {
		a.Master += ":" + strconv.Itoa(cluster.DefaultPort)
	}
	if verbose {
		a.Log = func(s string) { fmt.Fprintf(os.Stderr, "agent: %s\n", s) }
	}
	// An agent that outlives its master would hold the node's test files
	// open forever, so a signal shuts it down like any other process.
	done := make(chan int, 1)
	go func() { done <- runAgent(a) }()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case code := <-done:
		return code
	case <-sig:
		return fail(1, "agent: interrupted")
	}
}

func runAgent(a *cluster.Agent) int {
	if err := a.Run(); err != nil {
		return fail(1, "agent: %v", err)
	}
	return 0
}

// startCluster builds a master from the configuration, brings the cluster up
// and returns it ready to run tests.
func startCluster(cfg *config.Config, log func(string)) (*cluster.Master, error) {
	entries, err := cluster.ParseHostsFile(cfg.ClusterFile)
	if err != nil {
		return nil, err
	}
	want := cfg.MaxThreads
	if want == 0 {
		// -+m without -t: every line of the cluster file is a worker, which
		// is what cluster mode meant in iozone.
		cfg.MinThreads, cfg.MaxThreads, cfg.Threads = len(entries), len(entries), len(entries)
	} else if want > len(entries) {
		return nil, fmt.Errorf("-t %d asks for %d workers but %s lists %d: add lines to the cluster file (a host may be listed more than once) or lower -t",
			want, want, cfg.ClusterFile, len(entries))
	}
	m := &cluster.Master{
		Cfg: cfg, Entries: entries,
		Bind: cfg.ClusterBind, Port: cfg.ClusterPort, Host: cfg.ClusterHost,
		Launcher: cfg.Launcher, NoLaunch: cfg.ClusterNoLaunch,
		Timeout: cfg.ClusterTimeout, Log: log,
	}
	if m.Timeout == 0 {
		m.Timeout = 2 * time.Minute
		if cfg.ClusterNoLaunch {
			// Someone has to walk to each node and start an agent.
			m.Timeout = 10 * time.Minute
		}
	}
	if err := m.Start(); err != nil {
		return nil, err
	}
	return m, nil
}
