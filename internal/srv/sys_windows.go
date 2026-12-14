//go:build windows

package srv

import (
	"syscall"
	"unsafe"
)

// memoryStatusEx mirrors MEMORYSTATUSEX; cbSize is part of the ABI contract.
type memoryStatusEx struct {
	cbSize                  uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

var (
	k32            = syscall.NewLazyDLL("kernel32.dll")
	procMemStatus  = k32.NewProc("GlobalMemoryStatusEx")
	procDiskFree   = k32.NewProc("GetDiskFreeSpaceExW")
	procSystemTime = k32.NewProc("GetSystemTimes")
)

// memInfoMB is os.totalmem()/os.freemem() in megabytes.
func memInfoMB() (int64, int64) {
	var st memoryStatusEx
	st.cbSize = uint32(unsafe.Sizeof(st))
	r, _, _ := procMemStatus.Call(uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return 16384, 8192
	}
	return int64(st.ullTotalPhys / 1048576), int64(st.ullAvailPhys / 1048576)
}

// diskFreeBytes is fs.statfsSync(dir).bavail * bsize.
func diskFreeBytes(dir string) int64 {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var freeToCaller, total, totalFree uint64
	r, _, _ := procDiskFree.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeToCaller)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 {
		return 0
	}
	return int64(freeToCaller)
}

// cpuSampler holds the previous GetSystemTimes reading so the percent is a
// delta like os.cpus() deltas, not a since-boot average.
type cpuSampler struct {
	idle   uint64
	busy   uint64
	primed bool
}

var cpuSample cpuSampler

// systemCPUPercent returns 0-100 system load, or -1 when no delta is ready
// yet (the first call after start always reports -1, exactly like the JS).
func systemCPUPercent() int {
	var idle, kernel, user uint64
	r, _, _ := procSystemTime.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r == 0 {
		return -1
	}
	// Windows counts idle inside kernel time, so busy = kernel + user - idle.
	busy := kernel + user
	if busy < idle {
		busy = 0
	} else {
		busy -= idle
	}
	prev := cpuSample
	cpuSample = cpuSampler{idle: idle, busy: busy, primed: true}
	if !prev.primed {
		return -1
	}
	dIdle := idle - prev.idle
	dBusy := busy - prev.busy
	total := dIdle + dBusy
	if total == 0 {
		return -1
	}
	pct := int(float64(dBusy) / float64(total) * 100)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct
}
