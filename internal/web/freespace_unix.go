//go:build unix

package web

import "golang.org/x/sys/unix"

// freeSpace reports the bytes available to Allister on dir's filesystem.
var freeSpace = func(dir string) (uint64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return st.Bavail * uint64(st.Bsize), true //nolint:gosec // G115: Bsize is a positive block size
}
