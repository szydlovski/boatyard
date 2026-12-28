//go:build linux || darwin || freebsd

package engine

import (
	"io/fs"
	"os"
	"syscall"
)

// onDisk is what a file takes, which for one with holes is less than its size.
func onDisk(fi fs.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int64(st.Blocks) * 512
	}
	return fi.Size()
}

// sameFS reports whether two paths are on one file system.
func sameFS(a, b string) bool {
	dev := func(p string) (uint64, bool) {
		fi, err := os.Stat(p)
		if err != nil {
			return 0, false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, false
		}
		return uint64(st.Dev), true
	}
	x, ok1 := dev(a)
	y, ok2 := dev(b)
	return ok1 && ok2 && x == y
}
