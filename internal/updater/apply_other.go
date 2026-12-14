//go:build !windows

package updater

import (
	"os/exec"
	"time"
)

// The launcher ships for Windows only; these stubs keep `go vet ./...` and the
// tests honest on any other machine without pretending the swap works there.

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
	return exec.Command(exe, args...), nil
}

func waitForProcess(pid int, timeout time.Duration) {
	time.Sleep(50 * time.Millisecond)
}
