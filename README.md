# achilles

A filesystem benchmark derived from iozone 3.397: the same tests, flags and
`-R` report format, with the measurement problems fixed and a new way to read
the results. It is one static binary with no dependencies.

> **Licensing, read first.** iozone's license allows free use and
> distribution provided its copyright notice stays intact, but reserves the
> right to publish derivative works to the original author. achilles
> reimplements iozone's tests from its source, so it is very likely a
> derivative work. Using it, and distributing it inside your own organisation,
> is covered; publishing it (a public repository, a package, a product, or
> results you present as iozone's) likely needs permission from the iozone
> authors (iozone.org). That notice is reproduced in `NOTICE`. This is not
> legal advice.

## What is different from iozone 3.397

| | iozone 3.397 | achilles |
|---|---|---|
| Data written | Zero pages with an 8-byte marker. A 1 MiB test file gzips to 1,581 bytes (663:1) and every block is a duplicate, so compressing or deduplicating storage (ZFS with lz4, btrfs, VDO, most arrays) measures the compressor | Incompressible random data with every 4 KiB block uniquely stamped. `--pattern=classic` reproduces the original byte for byte; `compress:N` and `dedupe:N` test data reduction on purpose |
| Short cells | One timer resolution subtracted from every interval; sub-microsecond cells reported as absurd rates (64 KiB cells at tens of GB/s) with one warning at the end | Nothing subtracted. Cells shorter than 100 µs are flagged and drawn hatched |
| Columns | Fixed `%8ld` columns fuse on fast hardware (`930930416064188` is two numbers) | Every value has a separating space; the `-R` section is format-compatible |
| Stonewall | A thread that never ran before the first finished is silently reported as 0.00 | Per-thread completion is recorded and imbalance is explained in plain words |
| CPU time | Process-wide, tick-granular | Per thread, nanosecond-precise (`CLOCK_THREAD_CPUTIME_ID`) |
| Latency | Optional log files | p50/p90/p99/p99.9/max for every cell by default |
| Context | None | CPU caches, memory, dirty-page limits, filesystem, mount options and device stack recorded with every run and drawn on the report |
| Interpretation | None | Findings: page-cache scope, cache and dirty-limit cliffs, record-size saturation, allocation cost, environment traps |
| Output | Text, BIFF `.xls`, a gnuplot pipeline that interpolates cliffs away | Versioned JSON, interactive HTML, `.xlsx` with native 3D surface charts, CSV |
| Tests 11/12 | HP-UX only; test 8 silently does nothing outside throughput mode | `pwritev`/`preadv` run natively on Linux; test 8 is explained, not silently skipped |
| Throughput surfaces | Throughput mode fixes one file size and one record size: a concurrency run produces a table of thread counts, nothing to plot | Repeating `-s`/`-r` sweeps a workers x file x record grid, drawn as a 3D surface with the axes chosen in the report |
| Clusters | `rsh` to each node, listeners on both sides across four port ranges, a separate time server for clock sync, and a failed node hangs the run | `ssh` (or any shell you name), agents dial out so only the master needs a port, clock offsets measured in-band, and a node that cannot start is named and reported before any test begins |
| `-q` | Assigns the wrong variable when the maximum is unset | Fixed |

## Building

Nothing is prebuilt: you build achilles on the machine you run it on (or
cross-compile from any of them). One script per platform family sets up what
it needs and produces a static binary.

| Platform | Run | Needs |
|---|---|---|
| Ubuntu, Debian and other Linux | `./build.sh` | a shell, `tar`, and `curl` or `wget` (it installs `curl` if neither exists) |
| macOS | `./build.sh` | nothing beyond the base system |
| FreeBSD | `sh build.sh` | nothing beyond the base system (it uses `fetch`) |
| Windows 10 or 11 | double-click `build.cmd`, or run `.\build.ps1` in PowerShell | nothing beyond the base system (Windows PowerShell 5.1) |

What the scripts do:

1. Reuse an installed Go if it is 1.22 or newer. Otherwise look up the current
   Go release, download it from `dl.google.com`, verify its SHA-256 checksum
   and install it in your home directory (`~/.local/go`, or
   `%LOCALAPPDATA%\achilles\go` on Windows). No administrator rights are
   needed, and nothing outside that directory changes. The scripts refuse to
   replace a directory that is not a Go installation.
2. Run `go vet` and the unit tests (the tests do real file I/O in a temporary
   directory).
3. Build `bin/achilles` (`bin\achilles.exe` on Windows): static, CGO
   disabled, version stamped from `VERSION`.

| `build.sh` | `build.ps1` / `build.cmd` | Effect |
|---|---|---|
| `--cross` | `-Cross` | also build Linux, macOS, FreeBSD and Windows (amd64 and arm64) into `bin/<os>-<arch>/` |
| `--no-test` | `-NoTest` | skip `go vet` and the tests |
| `--go 1.25.1` | `-GoVersion 1.25.1` | install and use a specific Go version |
| `GO_INSTALL_DIR=dir` | `-InstallDir dir` | where Go is installed |
| `GO_ARCHIVE=go.tar.gz` | `-GoArchive go.zip` | install Go from a local archive (air-gapped machines) |
| `GO_DOWNLOAD_BASE=url` | `-DownloadBase url` | download from a mirror |

If PowerShell refuses to run `build.ps1` ("running scripts is disabled"),
use `build.cmd`: it starts PowerShell with the policy bypassed for this
script only. `make`, `make cross` and `make quick` call `build.sh`.

To install, copy the binary somewhere on your PATH:

```sh
sudo install -m 0755 bin/achilles /usr/local/bin/achilles
```

**How the scripts were tested.** `build.sh` on Ubuntu 24.04 under `dash`:
with an installed Go 1.22, and with a fresh download of Go 1.27.1 through a
local mirror, including a tampered checksum (refused, nothing installed), a
non-Go install directory (refused, left untouched) and an offline archive. It
is shellcheck-clean and parses under `dash` and `bash --posix`. `build.ps1`
ran the same paths under PowerShell 7.5 on Linux, and `build.cmd` ran under
Wine's `cmd.exe`. They have not yet run on real macOS, FreeBSD or Windows
machines.

## Quick start

```sh
achilles sysinfo /mnt/data                         # what the report will know about this machine
achilles -a -g 8g --out nvme                        # full sweep: nvme.json and nvme.html
achilles -a -I -y 4k -q 1m -g 4g --runs 3 --out nvme-direct   # device only, 3 runs per cell
achilles -i0 -i1 -i2 -t 8 -s 2g -r 128k -e --html threads.html
achilles report nvme.json --xlsx nvme.xlsx --csv nvme.csv
achilles compare before.json after.json --threshold 5 --fail-on-regression
achilles -+m nodes.txt -s 4g -r 1m -i0 -i1 -i2 -e --out cluster  # across a cluster
```

The examples assume the binary is on your PATH as `achilles` (otherwise use
`bin/achilles`). Every classic flag keeps its meaning (`achilles -h` lists
them). The classic
table streams to the terminal as before; `--quiet` shows progress only.

**Measuring the device rather than RAM.** Files smaller than free memory are
served from the page cache. Either sweep past twice your RAM (`-g`), or use
`-I` (O_DIRECT). The report says which regime you measured.

## Reading the HTML report

Open the `.html` file in any browser. It is self-contained and makes no
network requests, so it works on air-gapped lab machines.

1. **The sentence under the title** says what was measured: filesystem,
   device, size range, date and host.
2. **The left rail** lists the tests. Each shows its peak throughput and a
   small line of how that peak moves with file size. Click a test to show it.
3. **Surface** (the default view) is the classic landscape: file size left to
   right, record size into the page, throughput as height.
   - Drag to rotate, scroll to zoom, double-click to reset. Arrow keys rotate
     when the plot has focus.
   - Point at the surface: the panel on the right shows the exact value, run
     count and spread, latency percentiles and CPU. Click to pin a point.
   - Translucent planes mark this machine's own limits (L1, L2, L3, the
     dirty-page limit, the page cache). Cliffs that line up with a plane are
     CPU cache or kernel behaviour, not storage.
   - Hatched cells ran for under 100 µs: read them as order-of-magnitude.
   - Missing cells (auto mode skips small records on large files) are gaps,
     not zeros.
4. **Measure** switches the height between throughput, operations per second,
   latency percentiles, CPU utilization, bytes per CPU-second and run-to-run
   variation. Colour always runs from worse (dark) to better (bright), so
   latency is not inverted by mistake.
5. **Heatmap** is the same data as a table with exact numbers and the
   boundaries as labelled rules between rows. Click a cell to find it on the
   surface.
6. **Slices** cuts the surface both ways: throughput against record size for
   several file sizes, and against file size for several record sizes.
7. **Workers** appears for throughput-mode runs: aggregate throughput by
   thread count, "all threads" (iozone's children see) against "wall clock"
   (parent sees), and one dot per thread; hollow dots were stopped by the
   stonewall.
8. **Comparing runs.** Click *Add a result to compare* (or drop a `.json` onto
   the page), or run `achilles compare a.json b.json --html diff.html`. The
   surface then shows percent change: red is worse, blue is better, around a
   zero plane. The line above the plot counts cells that moved by 5% or more.
9. **What this run shows** lists the automated findings; **How it was
   measured** records the host, device, data pattern, timer and command line.

## Excel workbook

`-b results.xlsx` (or `--xlsx`) writes one sheet per test with the matrix, a
colour-scale heatmap and a native Excel 3D surface chart, plus a Summary sheet
(host, device, findings) and a Data sheet (one row per measurement, with
latency and CPU). No macro is involved; the charts exist when the file opens.
`-b name.xls` is written as `name.xlsx`: the legacy BIFF format is gone.

Every XML part validates against the ECMA-376 schemas. LibreOffice has no
surface chart type, so it shows the tables and the chart axes but not the
surface; Excel draws it.

## Comparing runs and gating regressions

```text
$ achilles compare before.json after.json
Test              Cells   Geomean   Slower   Faster   Worst                  Best
Read                 67     -2.1%        3        0   -14.2% at 8M/256K      +3.0% at 2M/16K
```

A change counts when it is at least the threshold (default 5%) and outside
twice the combined run-to-run standard deviation, so measure with `--runs 3`
for gating. Cells shorter than 100 µs never count. `--fail-on-regression`
exits 1 when anything regressed. It warns when the runs are not comparable
(different data pattern, O_DIRECT, fsync timing, filesystem or host).

## Validation against the C original

Measured on a 1-vCPU Firecracker VM (ext4 on virtio-blk), with
`--pattern=classic` so both write identical bytes, ten alternating runs per
cell, medians:

| 16 MiB file | 4 KiB records, Go/C | 64 KiB records, Go/C |
|---|---|---|
| Write | 0.97 | 1.34 |
| Rewrite | 0.97 | 1.50 |
| Read | 0.98 | 1.39 |
| Re-read | 1.01 | 1.33 |
| Random read | 0.98 | 1.09 |
| Random write | 0.90 | 0.97 |

At 4 KiB records, where per-operation overhead is most exposed, the Go build is
within 3% of C except random write (10%). At 64 KiB it measures up to 50%
faster than C on sequential tests. Both drive the same kernel work, so a gap
that size means one side carries an artifact; the Go runs are the more
consistent (C's random-read cells ranged from 0.53 to 1.08 of their median),
but the C-side cause is not pinned down. Candidates are its buffer placement
and its microsecond `gettimeofday` timing. Treat the Go numbers as at least
as clean as C's, not as proof that Go does less work.

Two Go runtime effects had to be engineered out, and anyone porting a storage
benchmark to Go will meet them:

1. **The syscall wrapper.** `syscall.Read` and friends wrap every call in
   `entersyscall`/`exitsyscall` so the scheduler can hand the processor to
   other goroutines. A cached 4 KiB `pread` costs about 360 ns in C, 500 ns
   through `syscall.Pread` and 360 ns through `RawSyscall`. Benchmark threads
   own a locked OS thread and a dedicated `GOMAXPROCS` slot, so on 64-bit
   Linux every call they make goes straight to the kernel.
2. **sysmon.** Any standard-path syscall that blocks for more than 20 µs
   (fsync, open with truncation, unlink) lets the runtime's monitor thread
   retake the processor and then poll every 20 µs, backing off only over tens
   of milliseconds. On a small machine each wakeup preempted the benchmark: a
   cached 16 MiB re-read dropped from 18 GB/s to 12 GB/s with 16 to 32
   involuntary context switches per pass. Raw syscalls throughout, plus
   settling the heap between cells, removed it.

Throughput-mode workers are goroutines locked to OS threads with
`GOMAXPROCS` raised above the worker count, so threads compete in the kernel
as iozone's pthreads do rather than queueing in the Go scheduler.

## Methodology notes

- **Data.** The default random data repeats every 1 MiB (or twice the record
  size, if larger): beyond lz4's window, btrfs extents and ZFS records up to
  1 MiB, and cache-warm so memory-speed cells are not dominated by fetching
  source data. If your storage compresses in larger units (ZFS
  `recordsize=16M`), use `--pool 16m`. Rewrites carry a new generation stamp,
  so ZFS cannot skip them as no-op writes.
- **Verification.** `--verify` (or `-V`) checks every byte read against what
  was written and catches misdirected, torn, stale and corrupted blocks.
  Verification time is excluded from the timing.
- **Cold reads.** `--evict` drops the test file from the page cache before
  each first-pass read (re-reads stay warm, which is their point).
  `--drop-caches` drops the whole page cache instead and needs root.
- **Repetitions.** `--runs N` measures each cell N times and records mean,
  spread and coefficient of variation; cells varying by more than 10% are
  flagged.
- **Access order.** Random tests visit every record exactly once in a fixed
  shuffled order (as iozone did); data content differs between runs unless
  `--seed` is given.

## Clusters

`-+m` runs one test across several machines at once: a master coordinates and
an agent on each node does the I/O. This is how you measure a shared
filesystem (NFS, Lustre, GPFS, CephFS) or an array under load from more than
one client, because one machine usually cannot saturate it.

The cluster file is iozone's, so existing ones work unchanged. One line per
worker:

```text
# host            working dir     path to achilles on that node
node1  /mnt/scratch  /usr/local/bin/achilles
node1  /mnt/scratch  /usr/local/bin/achilles      # two workers on node1
node2  /mnt/scratch  /usr/local/bin/achilles
user@node3  /mnt/scratch  /usr/local/bin/achilles  /mnt/scratch/explicit.dat
```

Three fields are required; a fourth names that worker's test file. Listing a
host more than once runs that many workers there. `#` starts a comment.

```sh
achilles -+m nodes.txt -s 4g -r 1m -i0 -i1 -i2 -e --out cluster
```

That runs every worker in the file. `-t N` uses the first N lines instead,
and `-l N -u N` ramps the worker count, adding nodes in file order, so you
can see where a shared filesystem stops scaling.

**How it works.** The master listens on one port (20000 by default, `-+i` or
`--cluster-port`), starts an agent on each node over `ssh`, and waits for all
of them to join. Each agent gets the whole configuration over the wire, so
nothing has to be configured per node. Before each test every agent sets up
its workers and reports ready; the master releases them together. When the
first worker anywhere finishes its share, the master stonewalls the rest, as
iozone did. Results come back per worker and are merged, with each worker
attributed to its node.

**What is different from iozone's cluster mode.**

- Agents dial out to the master, so only the master needs an inbound port.
  iozone opened listeners on both sides across four port ranges, which NAT
  and host firewalls usually broke.
- Messages are newline-delimited JSON, so a cluster mixing architectures,
  word sizes and operating systems needs no agreement on struct layout.
- Clock offset between each node and the master is measured over the control
  connection during the join (NTP-style, smallest round trip wins) and
  reported. iozone needed a separate PIT time server (`-+H`, `-+P`) for this.
- A node that cannot run -- no such directory, not writable, wrong version --
  is named and reported *before the first test starts*, not half way through.
- Ctrl-C on the master shuts every agent down. Nothing is left running on the
  nodes, and partial results are still written.
- Every node's data streams are offset so no two workers anywhere write the
  same bytes; otherwise a deduplicating array would serve the whole cluster
  from one copy.
- Each node reports its own filesystem, device, CPUs and memory, and the
  report shows per-node throughput. A cluster aggregate hides a slow node,
  so achilles says when node rates differ by 2x or more.

**Prerequisites.** `achilles` must already be on each node at the path the
cluster file gives (build it there, or copy the static binary), and the
master must be able to `ssh` to each host without a password prompt. Set
`RSH` or `--launcher` to use something else (`rsh`, `pdsh`, a wrapper of your
own); it is invoked as `LAUNCHER <host> <command>`.

**When ssh is not available** -- a firewalled node, no keys, a Windows
machine -- use `--cluster-no-launch`. The master prints the exact command for
each node and waits:

```text
$ achilles -+m nodes.txt --cluster-no-launch -s 1g -r 1m -i0 -i1
cluster: not launching agents; start one per node with:
    /usr/local/bin/achilles agent --master head01:20000 --token 3e42f2... --tag 0   # on node1 (2 worker(s))
    /usr/local/bin/achilles agent --master head01:20000 --token 3e42f2... --tag 1   # on node2 (1 worker(s))
```

Run each line on its node and the test starts. Agents exit when the run ends.

**The run token** in those commands is generated per run and checked at join.
It stops two concurrent runs from stealing each other's agents; it is sent in
clear, so it is not a security control. The control connection is
unencrypted and unauthenticated beyond that token: run clusters on a trusted
network, as with iozone.

**How cluster mode was tested.** A four-worker, three-node cluster on one
machine (with a stand-in for `ssh`) for the normal path, ramping, worker
subsets and data verification; a node with an unusable work directory (named
and reported before the first test); a node the launcher cannot reach (the
launcher's own stderr is relayed, which is the diagnostic iozone lacked); an
agent with the wrong run token (refused); Ctrl-C mid-test (every agent gone,
master exits in about 200 ms, partial results still written); a full run
under the Go race detector (clean); and a heterogeneous cluster -- a Linux
master driving Windows agents under Wine, NTFS work directories, every byte
verified. It has not been run on a real multi-machine cluster, and the ssh
launch path has only been exercised through a stand-in.

**Surfaces from a cluster.** Repeat `-s` and `-r` and the run becomes a grid:
every file size against every record size at every worker count.

```sh
achilles -+m nodes.txt -l 4 -u 16 -s 1g -s 8g -r 64k -r 256k -r 1m -e --out scale
```

The HTML report then draws a 3D surface from it, with a control to choose
which two of the three axes to plot and which value to hold the third at. A
cluster run opens on workers against record size -- the scaling question you
ran it to answer -- and a single-machine run opens on the file size against
record size surface that `-a` produces. Every view follows the choice:
heatmap, slices and the readout all relabel themselves.

Mind the run time: the grid is workers x file sizes x record sizes x tests,
so three of each with a 4-to-16 worker ramp is 13 x 3 x 3 = 117 points per
test. Start small.

This works on a single machine too (`-t 8 -s 1g -s 8g -r 64k -r 1m`); it is
not cluster-only. Throughput mode used to fix one file size and one record
size, so there was nothing to plot and only the Workers view appeared.

**Reading cluster results.** The classic report gains a cluster block listing
each node, and each test shows a per-node breakdown. The HTML report's
Workers view has a node table and colours each thread's dot by the machine
that ran it. `--csv` writes a per-worker section with a `node` column. In the
JSON, `nodes` describes the machines and every entry in `worker_detail` has a
`node` field.

One number needs care: "wall clock" (iozone's *parent sees*) is measured by
the master from releasing the barrier to the last result arriving, less the
slowest node's one-way control latency. On a LAN that correction is tens of
microseconds. "All threads" (*children see*) is the sum of per-worker rates
and involves no network timing at all.

## Not ported

POSIX async I/O (`-H`, `-k`: use `-t`), remount between tests (`-U`: use
`--drop-caches`), telemetry files (`-X`, `-Y`), mmap/file I/O mixing (`-Z`),
the network speed test (`-+t`), record locking (`-+l`, `-+L`), shared files
(`-+V`), dedupe seed groups (`-+S`, `-+W`), short-circuit mode (`-+X`) and
`-+E`, `-+K`. Each fails with a message saying why and what to use instead.

Cluster mode (`-+m`) is supported; see [Clusters](#clusters). The PIT time
server (`-+H`, `-+P`) is obsolete: clock offsets are measured over the
control connection during the join.

## Platforms

**Linux** is the primary target (amd64, arm64, s390x and other 64-bit
architectures): direct system calls on the hot path, per-thread CPU time,
`posix_fadvise` eviction, dirty-page limits and the block-device stack in
reports.

**Windows** (10, 11 and Server; amd64 and arm64):
- `-I` uses `FILE_FLAG_NO_BUFFERING` and `-o` uses `FILE_FLAG_WRITE_THROUGH`;
  `-B` uses file mappings, `-W` uses `LockFileEx`.
- Time comes from the CPU's counter calibrated against
  `QueryPerformanceCounter`. Go's own clock on Windows only advances every
  0.5 to 15.6 ms, which reads short cells as zero.
- CPU time comes from `GetThreadTimes`, which is tick-granular: CPU figures
  for short cells are coarse.
- `--drop-caches` flushes the system file cache and purges the standby list
  (what RAMMap's "Empty Standby List" does) and needs an Administrator prompt.
  `--evict` is best effort (a non-cached reopen); `-I` is the reliable way to
  read uncached.
- Reports show the storage device's model, bus type and whether it incurs a
  seek penalty. Windows has no equivalent of Linux's dirty-page limit, so no
  such boundary is drawn.
- Verified under Wine (every unit test, every test group with data
  verification, throughput mode); not yet run on real Windows.

**macOS** uses `F_NOCACHE` for `-I` and the runtime's libc-backed calls.
**FreeBSD**, NetBSD and OpenBSD build with reduced host detection and
emulated vectored I/O; results say so.

## Result format

`--json` writes `achilles/result/v1`: all sizes in bytes, times in
nanoseconds, rates in bytes per second. Every cell carries throughput,
operations per second and elapsed time (each with mean, min, max, standard
deviation and CV), CPU, latency percentiles and flags (`short`, `noisy`,
`verify`, `emulated`). Throughput-mode tests carry per-thread detail. The
host, target, boundaries, configuration and findings travel with the data, so
a result file can be interpreted on its own.

## Layout

```text
build.sh             build script for Linux, macOS and FreeBSD
build.ps1, build.cmd build script for Windows
VERSION              version stamped into the binary
cmd/achilles/        entry point and subcommands (run, report, compare, sysinfo, agent)
internal/cli/        classic getopt parsing plus long options
internal/config/     configuration, test registry, auto-mode sweep rules
internal/bench/      the engine: single-stream tests, throughput mode, orchestration
internal/sysio/      raw-syscall file I/O, direct I/O, CPU clocks, per-OS code
internal/datagen/    data patterns, stamping and verification
internal/sysinfo/    CPU caches, memory, dirty limits, filesystem, device stack
internal/analysis/   findings
internal/report/     classic text, CSV, XLSX, HTML (assets/report.html)
internal/compare/    run comparison
internal/cluster/    distributed runs: protocol, master, node agent
internal/clock/      time source (CPU counter on Windows), calibration
internal/{hist,units,result}/  latency histogram, sizes, JSON schema
```
