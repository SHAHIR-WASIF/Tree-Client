//go:build windows

package mc

import (
	"os/exec"
	"strconv"
	"syscall"
)

// detach puts the game in its own process group so closing the launcher leaves
// Minecraft running, exactly like the Electron build did.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: 0x00000008 | 0x00000200, // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP
	}
}

// killTree stops the game and every child it spawned (natives loader, JVM
// helpers) via taskkill, which is the only reliable tree kill on Windows.
func killTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	kill := exec.Command("taskkill", "/PID", pid, "/T", "/F")
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := kill.Run(); err == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// pidAlive reports whether a pid is still running. Kept for the adopted-session
// path; the manager tracks its own children, so this is a cross-check only.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(0x1000 /* PROCESS_QUERY_LIMITED_INFORMATION */, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(handle)
	var code uint32
	if err := syscall.GetExitCodeProcess(handle, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}
