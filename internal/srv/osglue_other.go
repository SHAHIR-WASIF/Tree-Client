//go:build !windows

package srv

import (
	"os"
	"syscall"
)

// Non-Windows fallbacks so the package keeps building off Windows.

func hiddenProcAttr() *syscall.SysProcAttr { return nil }

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	return err == nil && p != nil
}
