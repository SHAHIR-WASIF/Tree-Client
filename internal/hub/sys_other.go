//go:build !windows

package hub

import "syscall"

func totalMemMB() int { return 16384 }

func freeSpaceAt(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
