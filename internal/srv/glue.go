package srv

import "runtime"

// isWindows is used by the few branches that shell out to Windows tools.
func isWindows() bool { return runtime.GOOS == "windows" }
