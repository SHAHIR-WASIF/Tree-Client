//go:build !windows

package srv

// Non-Windows fallbacks: the launcher ships for Windows, but the package must
// still build for the other GOOS values so `go vet` and cross checks work.

func memInfoMB() (int64, int64) { return 16384, 8192 }

func diskFreeBytes(string) int64 { return 0 }

func systemCPUPercent() int { return -1 }
