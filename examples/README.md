# Examples

Output from two real runs, so you can see the formats without running
anything. Both were measured on a small cloud VM (2 vCPU, 7.8 GiB RAM, ext4
on a virtio-blk disk), so the *numbers* are not interesting — the working
set fit in the page cache. The shape of the output is.

## Single machine

    achilles -a -n 64k -g 8m -q 1m -i 0 -i 1 -i 2 --out demo --csv demo.csv --xlsx demo.xlsx

| File | What it is |
|---|---|
| `demo-classic-output.txt` | the classic text report, as printed |
| `demo.json` | the complete result (`achilles/result/v1`); everything else is a view of this |
| `demo.html` | the interactive report: open it in a browser, drag the surface to rotate |
| `demo.csv` | one row per measurement |
| `demo.xlsx` | Excel workbook with native 3D surface charts, one sheet per metric |

## Cluster, swept into a surface

    achilles -+m cluster-hosts-example.txt -l 2 -u 4 \
             -s 1m -s 4m -s 16m -r 32k -r 128k -r 512k -i 0 -i 1 -i 2 -e --out cluster-demo

Three worker counts x three file sizes x three record sizes = 27 grid points,
which is what gives a throughput run a 3D surface. Open `cluster-demo.html`
and use "Across" and "Into the page" to choose which two of the three axes to
plot, and "At" to pick the value the third is held at.

| File | What it is |
|---|---|
| `cluster-hosts-example.txt` | the cluster file: one line per worker, iozone's format |
| `cluster-classic-output.txt` | the text report, with the cluster block and per-node throughput |
| `cluster-demo.json` | `nodes` describes the machines; every `worker_detail` entry names its node |
| `cluster-demo.html` | Surface: the 3D plot, with pickable axes. Workers: the node table, each thread coloured by machine |

This cluster run used three *simulated* nodes on one machine (a stand-in for
`ssh` that runs the command locally), which is why every node reports the
same hardware and why the warnings about node spread fire — up to four
workers were competing for two CPUs. On real nodes each would report its own.

To reproduce it, or to try cluster mode without a cluster, see
`cluster-hosts-example.txt` and the Clusters section of the main README.
