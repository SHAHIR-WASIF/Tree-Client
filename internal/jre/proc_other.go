//go:build !windows

package jre

import "os/exec"

func hideWindow(cmd *exec.Cmd) {}
