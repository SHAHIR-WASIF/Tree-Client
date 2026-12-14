//go:build windows

package hub

import (
	"syscall"
	"unsafe"
)

// memoryStatusEx mirrors MEMORYSTATUSEX; the cbSize field is part of the ABI.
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
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemory      = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetDiskFreeSpaceE = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// totalMemMB is os.totalmem()/1048576: the renderer uses it to cap the memory
// slider and to warn before the OS is starved.
func totalMemMB() int {
	var st memoryStatusEx
	st.cbSize = uint32(unsafe.Sizeof(st))
	r, _, _ := procGlobalMemory.Call(uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return 16384
	}
	return int(st.ullTotalPhys / 1048576)
}

// freeSpaceAt is fs.statfsSync(dest).bavail * bsize.
func freeSpaceAt(dir string) int64 {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var freeToCaller, total, totalFree uint64
	r, _, _ := procGetDiskFreeSpaceE.Call(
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
