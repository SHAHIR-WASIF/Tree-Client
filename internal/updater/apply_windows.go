//go:build windows

package updater

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// spawnDetached starts a process that is not tied to this one: no console, no
// shared job object, so the helper keeps running after the launcher exits.
func spawnDetached(exe string, args ...string) error {
	cmd, err := detachedCommand(exe, args...)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func detachedCommand(exe string, args ...string) (*exec.Cmd, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// DETACHED_PROCESS (0x8) | CREATE_NEW_PROCESS_GROUP (0x200)
		CreationFlags: 0x00000008 | 0x00000200,
		HideWindow:    true,
	}
	return cmd, nil
}

// waitForProcess blocks until pid exits or the timeout elapses. A pid that no
// longer opens has already exited, which is the normal case when the launcher
// quits fast.
func waitForProcess(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_, _ = windows.WaitForSingleObject(h, uint32(timeout/time.Millisecond))
}

// processAlive reports whether pid is still running (STILL_ACTIVE).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == 259 // STILL_ACTIVE
}
