package alert

import (
	"fmt"
	"strings"

	"boatyard/internal/metrics"
)

// DiskUsage reports free and total bytes of the filesystem at path.
type DiskUsage func(path string) (free, total uint64, err error)

// nearlyFull is the free space below which a failure is likely the disk's
// fault: what fails tidies up after itself, so a little is free again.
const nearlyFull = 256 << 20

// NameFullDisk adds to why something failed that the disk is full, when one
// of the paths' is. Programs that run out of space often fail with something
// else, like a broken pipe.
func NameFullDisk(why string, paths []string, usage DiskUsage) string {
	for _, s := range []string{"no space left", "disk is full", "disk space"} {
		if strings.Contains(strings.ToLower(why), s) {
			return why
		}
	}
	for _, p := range paths {
		if free, total, err := usage(p); err == nil && total > 0 && free < nearlyFull {
			return fmt.Sprintf("%s (the server's disk is full: %s left)", why, metrics.Size(free))
		}
	}
	return why
}
