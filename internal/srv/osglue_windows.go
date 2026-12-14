//go:build windows

package srv

import (
	"syscall"
	"unsafe"
)

const processQueryLimitedInformation = 0x1000

var (
	k32Proc      = syscall.NewLazyDLL("kernel32.dll")
	procOpenProc = k32Proc.NewProc("OpenProcess")
	procGetExit  = k32Proc.NewProc("GetExitCodeProcess")
	procCloseHan = k32Proc.NewProc("CloseHandle")
)

// hiddenProcAttr stops a console window flashing when java, wmic, netsh or
// tasklist start from a windowsgui build.
func hiddenProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}

// pidAlive is process.kill(pid, 0): the pid exists and has not exited.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, _, _ := procOpenProc.Call(
		uintptr(processQueryLimitedInformation),
		0,
		uintptr(pid),
	)
	if h == 0 {
		return false
	}
	defer procCloseHan.Call(h)
	var code uint32
	r, _, _ := procGetExit.Call(h, uintptr(unsafe.Pointer(&code)))
	if r == 0 {
		return false
	}
	const stillActive = 259
	return code == stillActive
}
