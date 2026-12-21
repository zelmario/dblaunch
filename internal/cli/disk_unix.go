//go:build unix

package cli

import "golang.org/x/sys/unix"

// freeBytes returns the space available to unprivileged users under path.
func freeBytes(path string) (uint64, bool) {
	var st unix.Statfs_t
	if unix.Statfs(path, &st) != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true
}
