//go:build !windows

package hub

// autostartOn is a no-op stub on platforms this build does not ship to.
func autostartOn() bool { return false }

// setAutostart is a no-op stub on platforms this build does not ship to.
func setAutostart(on bool) error { return nil }
