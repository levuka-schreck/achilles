package cli

// Usage is printed for -h / --help.
const Usage = `achilles: filesystem benchmark (derived from iozone 3.397)

Usage:
  achilles [options]                  run a benchmark (classic iozone-compatible flags)
  achilles report RUN.json... [-o report.html] [--xlsx F] [--csv F]
                                      render saved results; several runs open in compare view
  achilles compare BASE.json NEW.json [--threshold PCT] [--html F] [--fail-on-regression]
                                      cell-by-cell regression check
  achilles sysinfo [PATH]             show what achilles detects about the host and PATH
  achilles version

Classic options (same meaning as in iozone; sizes: bare number = KiB, or k/m/g):
  -a            auto mode: sweep file sizes 64K-512M x record sizes 4K-16M
  -A            auto mode, write and read tests only, all record sizes
  -z            with -a, keep small records for files above 16M (no crossover)
  -n SIZE       auto mode minimum file size          -g SIZE  maximum file size
  -y SIZE       auto mode minimum record size        -q SIZE  maximum record size
  -+x N         size multiplier between steps (default 2)
  -s SIZE       file size (repeatable)               -r SIZE  record size (repeatable)
  -i N          test to run (repeatable): 0 write/rewrite, 1 read/re-read,
                2 random read/write, 3 backward read, 4 record rewrite, 5 stride read,
                6 fwrite/re-fwrite, 7 fread/re-fread, 8 random mix (with -t),
                9 pwrite/re-pwrite, 10 pread/re-pread, 11 pwritev, 12 preadv
  -E            include extension tests 9-12
  -+n           skip re-tests
  -I            O_DIRECT (F_NOCACHE on macOS)
  -o            O_SYNC writes       -+D  O_DSYNC       -+r  O_RSYNC|O_SYNC
  -e            include fsync in the timing          -c   include close in the timing
  -B            use mmap for I/O    -D   msync(MS_ASYNC) per op   -G  msync(MS_SYNC) per op
  -+A N         madvise on mapped files (0 normal, 1 random, 2 sequential, 3 dontneed, 4 willneed)
  -j N          stride read step, in records (default 17)
  -p            purge CPU cache before each op   -S SIZE cache size   -L N cache line bytes
  -J MS         compute delay before each op (excluded from timing)
  -K            jitter: periodically seek away during reads
  -W            lock the file (fcntl) during each test
  -+N           do not truncate existing files on sequential writes
  -f FILE       test file (default achilles.tmp in the current directory)
  -w            keep test files
  -t N          throughput mode with N threads    -l N / -u N  sweep thread counts from l to u
                repeat -s and -r to sweep sizes too: every -s runs against every -r at
                every thread count, which is what gives throughput mode a 3D surface
  -F F1 F2 ...  one file per thread (default achilles.DUMMY.N next to -f)
  -x            disable the stonewall             -C   show per-thread transfer counts
  -d US         microseconds between releasing threads
  -+p PCT       share of readers in the mixed workload   -+B  sequential mixed workload
  -+k           keep the aggregate data set constant as threads increase
  -P CPU        pin threads starting at this CPU
  -O            report operations/second         -N   report microseconds/operation
  -R            print the Excel-style text report
  -b FILE       write an Excel workbook (.xlsx) with 3D surface charts
  -+u           report CPU utilization
  -Q            write per-op offset/latency files (wol.dat, rwol.dat, rol.dat, rrol.dat)
  -V N, -+d     verify every read
  -+w PCT       dedupable data percentage (same as --pattern=dedupe:PCT)
  -+Z           iozone 3.397 data (same as --pattern=classic)
  -+q SEC       pause between tests
  -M            print machine details        -h help      -v version

achilles options:
  --pattern P       data written: random (default: incompressible, every 4 KiB block unique),
                    classic (byte-identical to iozone 3.397: ~660:1 compressible),
                    zero, compress:PCT, dedupe:PCT
  --pool SIZE       repeat distance of random data (default 1M); raise it above your storage's
                    compression unit if that is larger (e.g. ZFS recordsize=16M)
  --runs N          measure every cell N times; report mean and variation
  --evict           drop the test file from the page cache before each first-pass read
  --drop-caches     drop the whole page cache instead (root)
  --verify          check every byte read (verification time is excluded)
  --no-latency      skip per-operation timing (no percentiles; lowest overhead)
  --histograms      store full latency histograms in the JSON
  --min-duration D  flag cells whose timed region is shorter than D (default 100us)
  --json FILE       save the complete result      --html FILE  interactive 3D report
  --csv FILE        one row per measurement       --xlsx FILE  Excel workbook (same as -b)
  --out PREFIX      shorthand for --json PREFIX.json --html PREFIX.html
  --label TEXT      name this run in reports and comparisons
  --trace DIR       per-op CSV traces for every pass
  --seed N          fix access order and data content (reproducible runs)
  --quiet           no classic table; progress and summary only

Cluster mode (-+m): one master coordinates, an agent on each node does the I/O.
The cluster file is iozone's format -- "host workdir path-to-achilles [testfile]",
one line per worker, so a host listed twice runs two workers there:
  -+m FILE              run across the nodes in FILE (implies throughput mode)
  -s SIZE -r SIZE       repeat either to sweep: every -s runs against every -r,
                        at every worker count, which is what draws a 3D surface
  --cluster FILE        same as -+m
  -t N                  use the first N lines of the cluster file (default: all)
  -l N -u N             ramp the worker count, adding nodes in file order
  -+i PORT              master control port (default 20000)
  --cluster-port PORT   same as -+i        --cluster-bind ADDR  listen address
  --cluster-host NAME   how agents reach the master (default: this hostname)
  --launcher CMD        remote shell to start agents (default: $RSH, else ssh)
  --cluster-no-launch   do not start agents; print the command to run on each node
  --cluster-timeout D   how long to wait for agents to join (default 2m)
  achilles agent --master HOST:PORT ...    the node side; see 'achilles agent --help'

Examples:
  achilles -a -g 2g --out laptop-ssd                 full surface, JSON + HTML report
  achilles -a -I -g 4g -y 4k -q 1m --runs 3 --out nvme-direct
  achilles -i0 -i1 -i2 -t 8 -s 1g -r 128k -e --html tp.html
  achilles compare before.json after.json --threshold 5 --fail-on-regression
  achilles -+m nodes.txt -s 4g -r 1m -i0 -i1 -i2 -e --out cluster   across a cluster
  achilles -+m nodes.txt -l 4 -u 16 -s 1g -s 8g -r 64k -r 1m -e --out scale
                                                   cluster surface: workers x size
`
