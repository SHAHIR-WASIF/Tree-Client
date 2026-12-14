package jre

import (
	"encoding/json"
	"io"
	"os/exec"
)

func jsonDecode(r io.Reader, v any) error { return json.NewDecoder(r).Decode(v) }

// hideWindow keeps a spawned java.exe probe from flashing a console window.
// Implemented per platform; see proc_windows.go / proc_other.go.

func hideWindowCommand(cmd *exec.Cmd) { hideWindow(cmd) }
