package bench

import (
	"fmt"
	"sync/atomic"

	"achilles/internal/config"
	"achilles/internal/hist"
	"achilles/internal/result"
)

// Coordinator lets a cluster master drive a throughput test that is running
// on several machines at once. The local (single-node) path does not use one.
//
// It exists so the cluster code can reuse the ordinary throughput engine
// rather than reimplementing the measurement: the only things that differ on
// a cluster node are when workers are released and when the stonewall falls.
type Coordinator interface {
	// Barrier blocks until every node's workers are set up and the master
	// releases them. An error here abandons the test.
	Barrier(seq int) error

	// Stonewall is handed the flag that freezes this node's measurement.
	// The implementation sets it when any node reports a finished worker,
	// and must not block. The returned function is called when the test
	// ends, whether or not the stonewall fell.
	Stonewall(seq int, wall *atomic.Bool) (cancel func())

	// LocalDone reports that a worker on this node finished its whole
	// share, so the master can stonewall the rest of the cluster. It must
	// not block: it is called from a benchmark worker.
	LocalDone(seq int)
}

// ClusterRunner runs throughput tests on one cluster node, on command from
// the master. It is the agent's view of the benchmark engine.
type ClusterRunner struct {
	tp   *tpRunner
	stop stopFlag
}

// NewClusterRunner prepares a node to run tests. cfg must already be a
// throughput-mode configuration with MaxThreads set to this node's worker
// count. warn receives diagnostics for the master's log.
// streamBase offsets this node's data streams so they never collide with
// another node's.
func NewClusterRunner(cfg *config.Config, coord Coordinator, streamBase int, warn func(string)) (*ClusterRunner, error) {
	if cfg.Mode != config.ModeThroughput {
		return nil, fmt.Errorf("cluster mode runs throughput tests only")
	}
	if coord == nil {
		return nil, fmt.Errorf("a cluster runner needs a coordinator")
	}
	if warn == nil {
		warn = func(string) {}
	}
	r := &ClusterRunner{}
	tp, err := newTPStream(cfg, &r.stop, warn, streamBase)
	if err != nil {
		return nil, err
	}
	tp.coord = coord
	r.tp = tp
	return r, nil
}

// RunTest runs one test with this node's workers and returns their results.
// seq identifies the test to the coordinator, so the barrier and stonewall
// of one test are never confused with another's.
func (r *ClusterRunner) RunTest(seq int, metric string, workers int, fileSize, recSize int64) (*result.ThroughputTest, error) {
	if workers < 1 {
		return nil, fmt.Errorf("worker count %d", workers)
	}
	if workers > len(r.tp.files) {
		return nil, fmt.Errorf("asked for %d workers, this node was set up for %d", workers, len(r.tp.files))
	}
	if _, ok := config.MetricByKey(metric); !ok {
		return nil, fmt.Errorf("unknown metric %q", metric)
	}
	r.tp.seq = seq
	return r.tp.runTest(metric, workers, fileSize, recSize)
}

// Latency returns the merged latency histogram of the last test, or nil if
// latency recording is off.
func (r *ClusterRunner) LastLatency() *hist.Histogram { return r.tp.lastLat }

// Stop asks the workers to abandon the current test.
func (r *ClusterRunner) Stop() { r.stop.Store(true) }

// Close releases buffers and removes this node's test files.
func (r *ClusterRunner) Close() { r.tp.close() }
