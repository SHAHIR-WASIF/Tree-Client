//go:build windows

package jre

import (
	"os/exec"
	"syscall"
)

// hideWindow suppresses the console window a spawned child would otherwise pop
// on Windows. Without it every `java -version` probe flashes a black box.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}
