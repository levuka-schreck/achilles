//go:build linux

package sysinfo

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func collectHost(h *Host) {
	h.OS = "Linux"
	if rel := osRelease(); rel != "" {
		h.OS = rel
	}
	var u syscall.Utsname
	if syscall.Uname(&u) == nil {
		h.Kernel = "Linux " + cstr(u.Release[:])
	}

	if f, err := os.Open("/proc/cpuinfo"); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		hyper := false
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), ":")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case h.CPUModel == "" && (k == "model name" || k == "Model" || k == "cpu model" || k == "Hardware"):
				h.CPUModel = v
			case k == "flags" && strings.Contains(" "+v+" ", " hypervisor "):
				hyper = true
			}
		}
		f.Close()
		if hyper {
			h.Hypervisor = "yes"
			vendor := strings.TrimSpace(readTrim("/sys/class/dmi/id/sys_vendor") + " " + readTrim("/sys/class/dmi/id/product_name"))
			if vendor != "" {
				h.Hypervisor = vendor
			}
		}
	}

	// Caches as seen by CPU 0.
	idx, _ := filepath.Glob("/sys/devices/system/cpu/cpu0/cache/index*")
	for _, d := range idx {
		lvl, _ := strconv.Atoi(readTrim(d + "/level"))
		sz := parseSysSize(readTrim(d + "/size"))
		if lvl == 0 || sz == 0 {
			continue
		}
		h.Caches = append(h.Caches, Cache{Level: lvl, Type: readTrim(d + "/type"), SizeBytes: sz,
			SharedCPUs: countCPUList(readTrim(d + "/shared_cpu_list"))})
	}
	sort.Slice(h.Caches, func(i, j int) bool {
		if h.Caches[i].Level != h.Caches[j].Level {
			return h.Caches[i].Level < h.Caches[j].Level
		}
		return h.Caches[i].Type < h.Caches[j].Type
	})
	nodes, _ := filepath.Glob("/sys/devices/system/node/node[0-9]*")
	h.NUMANodes = len(nodes)
	h.Governor = readTrim("/sys/devices/system/cpu/cpu0/cpufreq/scaling_governor")

	mem := meminfo()
	h.MemTotal, h.MemAvailable = mem["MemTotal"], mem["MemAvailable"]
	if h.MemAvailable == 0 {
		h.MemAvailable = mem["MemFree"] + mem["Cached"]
	}

	d := &Dirty{
		Ratio:           int(readInt("/proc/sys/vm/dirty_ratio")),
		BackgroundRatio: int(readInt("/proc/sys/vm/dirty_background_ratio")),
		Bytes:           readInt("/proc/sys/vm/dirty_bytes"),
		BackgroundBytes: readInt("/proc/sys/vm/dirty_background_bytes"),
		ExpireCentisecs: int(readInt("/proc/sys/vm/dirty_expire_centisecs")),
	}
	// The kernel applies ratios to "dirtyable" memory (free + file-backed
	// pages); MemAvailable is a close, conservative stand-in.
	base := h.MemAvailable
	switch {
	case d.Bytes > 0:
		d.ThresholdBytes = d.Bytes
	case d.Ratio > 0 && base > 0:
		d.ThresholdBytes = base * int64(d.Ratio) / 100
	}
	switch {
	case d.BackgroundBytes > 0:
		d.BackgroundThresholdBytes = d.BackgroundBytes
	case d.BackgroundRatio > 0 && base > 0:
		d.BackgroundThresholdBytes = base * int64(d.BackgroundRatio) / 100
	}
	if d.Ratio > 0 || d.Bytes > 0 {
		h.Dirty = d
	}
}

func collectTarget(t *Target) {
	dir := t.Path
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = filepath.Dir(dir)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	var sfs syscall.Statfs_t
	if syscall.Statfs(dir, &sfs) == nil {
		t.FSBlockSize = int64(sfs.Bsize)
		t.TotalBytes = int64(sfs.Blocks) * int64(sfs.Bsize)
		t.FreeBytes = int64(sfs.Bavail) * int64(sfs.Bsize)
		t.FSType = fsMagic[int64(uint32(sfs.Type))]
	}

	// Longest mount point that prefixes dir wins.
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return
	}
	defer f.Close()
	var best []string
	bestLen := -1
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		mp := unescape(fields[4])
		if !(dir == mp || mp == "/" || strings.HasPrefix(dir, mp+"/")) {
			continue
		}
		if len(mp) >= bestLen {
			best, bestLen = fields, len(mp)
		}
	}
	if best == nil {
		return
	}
	sep := 6
	for sep < len(best) && best[sep] != "-" {
		sep++
	}
	t.MountPoint = unescape(best[4])
	t.MountOptions = best[5]
	if sep+3 < len(best) {
		t.FSType = best[sep+1]
		t.MountSource = unescape(best[sep+2])
		t.SuperOptions = best[sep+3]
	}
	if majmin := best[2]; !strings.HasPrefix(majmin, "0:") {
		t.Device = blockDevice(majmin)
	}
}

// blockDevice resolves major:minor to a disk, walking device-mapper and md
// slaves down to the physical devices.
func blockDevice(majmin string) *Device {
	link, err := filepath.EvalSymlinks("/sys/dev/block/" + majmin)
	if err != nil {
		return nil
	}
	name := filepath.Base(link)
	disk := name
	if _, err := os.Stat(link + "/partition"); err == nil {
		disk = filepath.Base(filepath.Dir(link))
	}
	d := &Device{Name: name}
	stack := []string{name}
	if disk != name {
		stack = append(stack, disk)
	}
	// Follow slaves (dm, md, bcache) to the bottom of the stack.
	cur := disk
	for depth := 0; depth < 6; depth++ {
		slaves, _ := filepath.Glob("/sys/block/" + cur + "/slaves/*")
		if len(slaves) == 0 {
			break
		}
		var names []string
		for _, s := range slaves {
			names = append(names, filepath.Base(s))
		}
		sort.Strings(names)
		stack = append(stack, strings.Join(names, "+"))
		cur = names[0]
		if p, err := filepath.EvalSymlinks("/sys/class/block/" + cur); err == nil {
			if _, err := os.Stat(p + "/partition"); err == nil {
				cur = filepath.Base(filepath.Dir(p))
				stack = append(stack, cur)
			}
		}
	}
	if len(stack) > 1 {
		d.Stack = stack
	}
	if dmName := readTrim("/sys/block/" + disk + "/dm/name"); dmName != "" {
		d.Name = name + " (" + dmName + ")"
	}
	// Queue settings come from the top of the stack (what the fs submits to);
	// the model comes from the physical device at the bottom.
	q := "/sys/block/" + disk + "/queue/"
	if v := readTrim(q + "rotational"); v != "" {
		r := v == "1"
		d.Rotational = &r
	}
	// "none [mq-deadline] kyber bfq" -> "mq-deadline"
	if sch := readTrim(q + "scheduler"); sch != "" {
		d.Scheduler = sch
		if i := strings.IndexByte(sch, '['); i >= 0 {
			if j := strings.IndexByte(sch[i:], ']'); j > 0 {
				d.Scheduler = sch[i+1 : i+j]
			}
		}
	}
	d.LogicalBlockSize = readInt(q + "logical_block_size")
	d.PhysicalBlockSize = readInt(q + "physical_block_size")
	d.ReadAheadKB = readInt(q + "read_ahead_kb")
	d.MaxSectorsKB = readInt(q + "max_sectors_kb")
	d.NrRequests = readInt(q + "nr_requests")
	d.WriteCache = readTrim(q + "write_cache")
	for _, cand := range []string{cur, disk} {
		for _, p := range []string{"/sys/block/" + cand + "/device/model", "/sys/block/" + cand + "/device/device/model"} {
			if m := readTrim(p); m != "" {
				d.Model = m
				return d
			}
		}
		if strings.HasPrefix(cand, "vd") {
			d.Model = "virtio-blk"
		}
	}
	return d
}

func meminfo() map[string]int64 {
	out := map[string]int64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(v)
		if len(fs) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fs[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fs) > 1 && fs[1] == "kB" {
			n *= 1024
		}
		out[k] = n
	}
	return out
}

func osRelease() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

func cstr[T int8 | uint8](b []T) string {
	var sb strings.Builder
	for _, c := range b {
		if c == 0 {
			break
		}
		sb.WriteByte(byte(c))
	}
	return sb.String()
}

// unescape decodes mountinfo's octal escapes (\040 for space, etc.).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				sb.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}
