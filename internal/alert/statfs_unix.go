//go:build linux || darwin || freebsd

package alert

import "syscall"

// StatFS reports free and total bytes. Total leaves out what the file system
// reserves for root (5% on ext4): programs can't use it, and counting it as
// used makes the disk look fuller than it is. df works out its percentage the
// same way.
func StatFS(path string) (free, total uint64, err error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, 0, err
	}
	bs, avail := uint64(s.Bsize), uint64(max(int64(s.Bavail), 0)) // FreeBSD's may be negative
	return avail * bs, (uint64(s.Blocks) - uint64(s.Bfree) + avail) * bs, nil
}
