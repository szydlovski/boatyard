//go:build linux

package alert

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// The disk is as full as df says, which leaves out what is reserved for root.
func TestStatFSAgreesWithDF(t *testing.T) {
	dir := t.TempDir()
	out, err := exec.Command("df", "-Pk", dir).Output()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil || len(lines) != 2 {
		t.Skip("no df here")
	}
	f := strings.Fields(lines[1])
	used, _ := strconv.ParseFloat(f[2], 64)
	avail, _ := strconv.ParseFloat(f[3], 64)
	free, total, err := StatFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	const slack = 64 << 10 // KB others may write in between
	if got := float64(total-free) / 1024; got < used-slack || got > used+slack {
		t.Errorf("used %.0f KB, df says %.0f", got, used)
	}
	if got := float64(free) / 1024; got < avail-slack || got > avail+slack {
		t.Errorf("free %.0f KB, df says %.0f", got, avail)
	}
}
