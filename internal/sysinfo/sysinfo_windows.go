//go:build windows

package sysinfo

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32                           = syscall.NewLazyDLL("kernel32.dll")
	ntdll                              = syscall.NewLazyDLL("ntdll.dll")
	procGlobalMemoryStatusEx           = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetLogicalProcessorInformation = kernel32.NewProc("GetLogicalProcessorInformation")
	procGetNumaHighestNodeNumber       = kernel32.NewProc("GetNumaHighestNodeNumber")
	procGetVolumePathNameW             = kernel32.NewProc("GetVolumePathNameW")
	procGetVolumeInformationW          = kernel32.NewProc("GetVolumeInformationW")
	procGetDiskFreeSpaceExW            = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGetDiskFreeSpaceW              = kernel32.NewProc("GetDiskFreeSpaceW")
	procRtlGetVersion                  = ntdll.NewProc("RtlGetVersion")
)

func collectHost(h *Host) {
	h.OS, h.Kernel = "Windows", "Windows NT"
	// RtlGetVersion reports the real version; GetVersionEx lies to
	// processes without a compatibility manifest.
	var vi struct {
		size, major, minor, build, platform uint32
		csd                                 [128]uint16
		spMajor, spMinor, suite             uint16
		productType, reserved               byte
	}
	vi.size = uint32(unsafe.Sizeof(vi))
	if st, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&vi))); st == 0 {
		name := fmt.Sprintf("Windows %d.%d", vi.major, vi.minor)
		if vi.major == 10 {
			name = "Windows 10"
			if vi.build >= 22000 {
				name = "Windows 11"
			}
		}
		if vi.productType != 1 { // not VER_NT_WORKSTATION
			name = "Windows Server"
		}
		if dv := regString(`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "DisplayVersion"); dv != "" {
			name += " " + dv
		}
		h.OS = fmt.Sprintf("%s (build %d)", name, vi.build)
		h.Kernel = fmt.Sprintf("Windows NT %d.%d.%d", vi.major, vi.minor, vi.build)
	}
	h.CPUModel = strings.TrimSpace(regString(`HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "ProcessorNameString"))
	vendor := strings.TrimSpace(regString(`HARDWARE\DESCRIPTION\System\BIOS`, "SystemManufacturer") + " " +
		regString(`HARDWARE\DESCRIPTION\System\BIOS`, "SystemProductName"))
	for _, v := range []string{"VMware", "VirtualBox", "QEMU", "KVM", "Xen", "Virtual Machine", "Amazon EC2", "Google Compute", "Parallels", "OpenStack"} {
		if strings.Contains(vendor, v) {
			h.Hypervisor = vendor
			break
		}
	}
	h.Caches = caches()

	var ms struct {
		length, load                                     uint32
		totalPhys, availPhys, totalPage, availPage       uint64
		totalVirtual, availVirtual, availExtendedVirtual uint64
	}
	ms.length = uint32(unsafe.Sizeof(ms))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		h.MemTotal, h.MemAvailable = int64(ms.totalPhys), int64(ms.availPhys)
	}
	var node uint32
	if r, _, _ := procGetNumaHighestNodeNumber.Call(uintptr(unsafe.Pointer(&node))); r != 0 {
		h.NUMANodes = int(node) + 1
	}
	// Windows' cache manager throttles writers differently from Linux's
	// dirty ratio and exposes no equivalent knob, so no dirty boundary.
}

// caches parses SYSTEM_LOGICAL_PROCESSOR_INFORMATION records by offset so
// the layout is right on both 32- and 64-bit Windows.
func caches() []Cache {
	var n uint32
	procGetLogicalProcessorInformation.Call(0, uintptr(unsafe.Pointer(&n)))
	if n == 0 {
		return nil
	}
	buf := make([]byte, n)
	if r, _, _ := procGetLogicalProcessorInformation.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return nil
	}
	ptr := int(unsafe.Sizeof(uintptr(0)))
	entry, union := 24, 8
	if ptr == 8 {
		entry, union = 32, 16
	}
	types := map[uint32]string{0: "Unified", 1: "Instruction", 2: "Data", 3: "Trace"}
	seen := map[[2]uint32]bool{}
	var out []Cache
	for off := 0; off+entry <= int(n); off += entry {
		if binary.LittleEndian.Uint32(buf[off+ptr:]) != 2 { // RelationCache
			continue
		}
		d := buf[off+union:]
		level, typ := uint32(d[0]), binary.LittleEndian.Uint32(d[8:])
		if seen[[2]uint32{level, typ}] {
			continue
		}
		seen[[2]uint32{level, typ}] = true
		mask := uint64(binary.LittleEndian.Uint32(buf[off:]))
		if ptr == 8 {
			mask = binary.LittleEndian.Uint64(buf[off:])
		}
		out = append(out, Cache{Level: int(level), Type: types[typ],
			SizeBytes: int64(binary.LittleEndian.Uint32(d[4:])), SharedCPUs: bits.OnesCount64(mask)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Level != out[j].Level {
			return out[i].Level < out[j].Level
		}
		return out[i].Type < out[j].Type
	})
	return out
}

func regString(path, name string) string {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var k syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, p, 0, syscall.KEY_READ, &k) != nil {
		return ""
	}
	defer syscall.RegCloseKey(k)
	nm, _ := syscall.UTF16PtrFromString(name)
	var typ, size uint32
	if syscall.RegQueryValueEx(k, nm, nil, &typ, nil, &size) != nil || size < 2 {
		return ""
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return ""
	}
	buf := make([]uint16, size/2+1)
	if syscall.RegQueryValueEx(k, nm, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func collectTarget(t *Target) {
	dir := t.Path
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = filepath.Dir(dir)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return
	}
	vol := make([]uint16, 1024)
	if r, _, _ := procGetVolumePathNameW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&vol[0])), uintptr(len(vol))); r == 0 {
		return
	}
	root := syscall.UTF16ToString(vol)
	t.MountPoint = root
	fsName := make([]uint16, 64)
	var serial, maxComp, flags uint32
	if r, _, _ := procGetVolumeInformationW.Call(uintptr(unsafe.Pointer(&vol[0])), 0, 0,
		uintptr(unsafe.Pointer(&serial)), uintptr(unsafe.Pointer(&maxComp)), uintptr(unsafe.Pointer(&flags)),
		uintptr(unsafe.Pointer(&fsName[0])), uintptr(len(fsName))); r != 0 {
		t.FSType = strings.ToLower(syscall.UTF16ToString(fsName))
		if flags&0x8000 != 0 { // FILE_VOLUME_IS_COMPRESSED
			t.MountOptions = "compressed"
		}
	}
	var freeToCaller, total, totalFree uint64
	if r, _, _ := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(&vol[0])), uintptr(unsafe.Pointer(&freeToCaller)),
		uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&totalFree))); r != 0 {
		t.FreeBytes, t.TotalBytes = int64(freeToCaller), int64(total)
	}
	var spc, bps, freeClusters, totalClusters uint32
	if r, _, _ := procGetDiskFreeSpaceW.Call(uintptr(unsafe.Pointer(&vol[0])), uintptr(unsafe.Pointer(&spc)),
		uintptr(unsafe.Pointer(&bps)), uintptr(unsafe.Pointer(&freeClusters)), uintptr(unsafe.Pointer(&totalClusters))); r != 0 {
		t.FSBlockSize = int64(spc) * int64(bps)
	}
	d := &Device{Name: strings.TrimSuffix(root, `\`), LogicalBlockSize: int64(bps)}
	storageProperties(root, d)
	t.Device = d
}

var busTypes = map[uint32]string{1: "SCSI", 2: "ATAPI", 3: "ATA", 4: "1394", 5: "SSA", 6: "Fibre Channel", 7: "USB",
	8: "RAID", 9: "iSCSI", 10: "SAS", 11: "SATA", 12: "SD", 13: "MMC", 14: "virtual", 15: "file-backed virtual",
	16: "Storage Spaces", 17: "NVMe", 18: "SCM", 19: "UFS"}

// storageProperties queries the disk behind a drive letter with
// IOCTL_STORAGE_QUERY_PROPERTY; a volume handle opened with no access
// rights is enough, so this works without Administrator.
func storageProperties(root string, d *Device) {
	letter := strings.TrimSuffix(root, `\`)
	if len(letter) != 2 || letter[1] != ':' {
		return // folder mount points and UNC paths: nothing to query
	}
	p, err := syscall.UTF16PtrFromString(`\\.\` + letter)
	if err != nil {
		return
	}
	h, err := syscall.CreateFile(p, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return
	}
	defer syscall.CloseHandle(h)
	const ioctlStorageQueryProperty = 0x2D1400
	query := func(property uint32) []byte {
		q := struct {
			propertyID, queryType uint32
			extra                 [4]byte
		}{propertyID: property}
		buf := make([]byte, 1024)
		var got uint32
		if syscall.DeviceIoControl(h, ioctlStorageQueryProperty, (*byte)(unsafe.Pointer(&q)), uint32(unsafe.Sizeof(q)),
			&buf[0], uint32(len(buf)), &got, nil) != nil {
			return nil
		}
		return buf[:got]
	}
	le := func(b []byte, off int) uint32 {
		if off+4 > len(b) {
			return 0
		}
		return binary.LittleEndian.Uint32(b[off:])
	}
	if b := query(0); len(b) >= 36 { // StorageDeviceProperty -> STORAGE_DEVICE_DESCRIPTOR
		str := func(off uint32) string {
			if off == 0 || int(off) >= len(b) {
				return ""
			}
			e := int(off)
			for e < len(b) && b[e] != 0 {
				e++
			}
			return strings.TrimSpace(string(b[off:e]))
		}
		model := strings.TrimSpace(str(le(b, 12)) + " " + str(le(b, 16)))
		if bus, ok := busTypes[le(b, 28)]; ok {
			model = strings.TrimSpace(model + " (" + bus + ")")
		}
		d.Model = model
	}
	if b := query(7); len(b) >= 9 { // StorageDeviceSeekPenaltyProperty
		rot := b[8] != 0
		d.Rotational = &rot
	}
	if b := query(6); len(b) >= 24 { // StorageAccessAlignmentProperty
		if l := le(b, 16); l > 0 {
			d.LogicalBlockSize = int64(l)
		}
		if ps := le(b, 20); ps > 0 {
			d.PhysicalBlockSize = int64(ps)
		}
	}
}
