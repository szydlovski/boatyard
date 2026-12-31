package load

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	cgroupRoot = "/sys/fs/cgroup"
	// jobsName is the control group of builds and drills. It lies beside
	// the one with all services, not in it, so the two compete as wholes: a
	// build with a hundred processes counts as one.
	jobsName = "boatyardjobs"
	// jobsWeight against the services' 100: about a tenth of the CPU while
	// they need all of it, and all of it while they need none.
	jobsWeight = 10
)

// meminfo is one line of /proc/meminfo in bytes, 0 when it isn't there.
func meminfo(name string) uint64 {
	b, _ := os.ReadFile("/proc/meminfo")
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == name+":" {
			kb, _ := strconv.ParseUint(f[1], 10, 64)
			return kb << 10
		}
	}
	return 0
}

// Memory is how much memory this machine has: what /proc says, or the limit
// of the container it is.
func Memory() uint64 {
	total := meminfo("MemTotal")
	if b, err := os.ReadFile(filepath.Join(cgroupRoot, "memory.max")); err == nil {
		if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil && (total == 0 || n < total) {
			total = n
		}
	}
	return total
}

// jobsMemory is the share of total that builds and drills get together: six
// tenths, but not less than a small build needs.
func jobsMemory(total uint64) uint64 {
	n := total * 6 / 10
	if small := uint64(768 << 20); n < small {
		n = min(small, total*8/10)
	}
	return n
}

// spare is what heavy jobs leave free for everything else, next to what that
// uses already: a sixteenth of total. Programs whose files no longer fit in
// memory come to a standstill long before the last byte is gone.
func spare(total uint64) uint64 {
	return min(max(total/16, 128<<20), 1<<30)
}

// DrillMemory is how much memory one restore drill gets: a quarter of the
// machine's, at least 512 MiB (MySQL doesn't start with much less) and at
// most 4 GiB. 0, no limit, when the machine's memory isn't known.
func DrillMemory() int64 {
	total := Memory()
	if total == 0 {
		return 0
	}
	return int64(min(max(total/4, 512<<20), 4<<30))
}

// RestoreRoom is how much memory should be free before a restore into a
// running database starts, and how much is: 0 when that isn't known. The
// database's own memory is there already.
func RestoreRoom() (need, free uint64) {
	return spare(Memory()) + 128<<20, meminfo("MemAvailable")
}

// DrillRoom is the same for a restore drill, which starts a database of its
// own: it can do with half of the most it may have.
func DrillRoom() (need, free uint64) {
	return spare(Memory()) + uint64(DrillMemory()/2), meminfo("MemAvailable")
}

// Box is the control group for what heavy jobs run. The zero Box is none:
// not Linux, not root, or an old kind of control groups.
type Box struct {
	// Parent is what Docker takes as cgroup parent, "" for none.
	Parent string
	// Memory is what everything in it may use together at most, in bytes.
	Memory uint64

	dir string
	// limit is what it may use now (see Fit), 0 for Memory.
	limit atomic.Uint64
	// strays are where Docker puts builds that name no parent; their steps
	// come and go, one group each.
	strays []string
}

func systemd() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// NewBox makes the control group, or sets it right. driver is Docker's own
// cgroup driver, which decides how a parent is named. memory limits it; 0
// picks a share of the machine's.
func NewBox(ctx context.Context, driver string, memory uint64) (*Box, error) {
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return &Box{}, fmt.Errorf("control groups v2 aren't mounted at %s", cgroupRoot)
	}
	if os.Geteuid() != 0 {
		return &Box{}, fmt.Errorf("Boatyard doesn't run as root")
	}
	total := Memory()
	if memory == 0 {
		memory = jobsMemory(total)
	}
	b := &Box{Memory: memory}
	switch {
	case driver == "systemd" && systemd():
		b.Parent = jobsName + ".slice"
		if err := setProperty(ctx, b.Parent, fmt.Sprintf("MemoryMax=%d", memory), fmt.Sprintf("CPUWeight=%d", jobsWeight), fmt.Sprintf("IOWeight=%d", jobsWeight)); err != nil {
			return &Box{}, err
		}
		if out, err := systemctl(ctx, "start", b.Parent); err != nil {
			return &Box{}, fmt.Errorf("start %s: %s", b.Parent, out)
		}
	case driver == "cgroupfs":
		b.Parent = "/" + jobsName
		if err := os.MkdirAll(filepath.Join(cgroupRoot, jobsName), 0o755); err != nil {
			return &Box{}, err
		}
		if err := os.WriteFile(filepath.Join(cgroupRoot, jobsName, "memory.max"), []byte(strconv.FormatUint(memory, 10)), 0); err != nil {
			return &Box{}, err
		}
		_ = os.WriteFile(filepath.Join(cgroupRoot, jobsName, "cpu.weight"), []byte(strconv.Itoa(jobsWeight)), 0)
		_ = os.WriteFile(filepath.Join(cgroupRoot, jobsName, "io.weight"), []byte("default "+strconv.Itoa(jobsWeight)), 0)
	default:
		return &Box{}, fmt.Errorf("Docker's cgroup driver is %q", driver)
	}
	b.dir = filepath.Join(cgroupRoot, b.Parent)
	if _, err := os.Stat(filepath.Join(b.dir, "memory.max")); err != nil {
		return &Box{}, fmt.Errorf("the control group %s has no memory limit: %w", b.Parent, err)
	}
	b.strays = []string{
		filepath.Join(cgroupRoot, "system.slice", "system.slice:docker:*"), // Docker with systemd
		filepath.Join(cgroupRoot, "docker", "buildkit", "*"),
	}
	_ = b.Freeze(false) // one that a crash left frozen
	return b, nil
}

// Limit is what builds may use now, and whether that is less than usual
// because the server has no more to give.
func (b *Box) Limit() (bytes uint64, short bool) {
	if n := b.limit.Load(); n > 0 {
		return n, n < b.Memory
	}
	return b.Memory, false
}

// Fit limits the box to what is left when everything else has what it uses
// and spare stays free. available is the memory the machine could still hand
// out. What the box uses already is taken back only once half of spare is
// gone too: something in it is ended then, not a service.
func (b *Box) Fit(available, spare uint64) {
	if b == nil || b.dir == "" || available == 0 {
		return
	}
	limit := b.Memory
	for _, d := range append(b.stray(), b.dir) {
		uses, ok := inUse(d)
		if !ok {
			continue
		}
		n := uses
		if available > spare || available < spare/2 {
			n = max(uses+available, spare) - spare
		}
		n = min(max(n, 64<<20), b.Memory)
		b.setLimit(d, n)
		limit = min(limit, n)
	}
	b.limit.Store(limit)
}

// Relax gives the box its usual limit back.
func (b *Box) Relax() {
	if b == nil || b.dir == "" || b.limit.Swap(0) == 0 {
		return
	}
	b.setLimit(b.dir, b.Memory)
}

func (b *Box) setLimit(dir string, n uint64) {
	_ = os.WriteFile(filepath.Join(dir, "memory.max"), []byte(strconv.FormatUint(n, 10)), 0)
}

// inUse is the memory a control group can't do without: not the files it has
// read, which the kernel drops when it needs room and calls available.
func inUse(dir string) (uint64, bool) {
	cur, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0, false
	}
	stat, err := os.ReadFile(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return 0, false
	}
	n, _ := strconv.ParseUint(strings.TrimSpace(string(cur)), 10, 64)
	files := field(stat, "active_file") + field(stat, "inactive_file")
	return max(n, files) - files, true
}

// Freeze stops everything in the box in its tracks, or lets it go on.
func (b *Box) Freeze(on bool) error {
	if b == nil || b.dir == "" {
		return nil
	}
	v := "0"
	if on {
		v = "1"
	}
	for _, d := range b.stray() {
		_ = os.WriteFile(filepath.Join(d, "cgroup.freeze"), []byte(v), 0)
	}
	return os.WriteFile(filepath.Join(b.dir, "cgroup.freeze"), []byte(v), 0)
}

func (b *Box) stray() (dirs []string) {
	for _, p := range b.strays {
		found, _ := filepath.Glob(p)
		dirs = append(dirs, found...)
	}
	return dirs
}

// Adopt gives builds outside the box its limits, each step on its own, until
// the function it returns is called: docker compose build can't be told where
// to run them.
func (b *Box) Adopt(ctx context.Context) (stop func()) {
	if b == nil || len(b.strays) == 0 {
		return func() {}
	}
	ctx, stop = context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(300 * time.Millisecond)
		defer t.Stop()
		known := map[string]bool{}
		for {
			for _, d := range b.stray() {
				if known[d] {
					continue
				}
				known[d] = true
				n, _ := b.Limit()
				b.setLimit(d, n)
				_ = os.WriteFile(filepath.Join(d, "cpu.weight"), []byte(strconv.Itoa(jobsWeight)), 0)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return stop
}

// Killed counts the processes in the box that were killed because it had no
// memory left.
func (b *Box) Killed() int {
	if b == nil || b.dir == "" {
		return 0
	}
	raw, err := os.ReadFile(filepath.Join(b.dir, "memory.events"))
	if err != nil {
		return 0
	}
	return int(field(raw, "oom_kill"))
}

func field(raw []byte, name string) uint64 {
	for line := range bytes.Lines(raw) {
		if f := strings.Fields(string(line)); len(f) == 2 && f[0] == name {
			n, _ := strconv.ParseUint(f[1], 10, 64)
			return n
		}
	}
	return 0
}

func systemctl(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// setProperty changes a unit until the next restart of the machine; Boatyard
// does it again at every start, so nothing stays behind on the disk.
func setProperty(ctx context.Context, unit string, props ...string) error {
	out, err := systemctl(ctx, append([]string{"set-property", "--runtime", unit}, props...)...)
	if err != nil {
		return fmt.Errorf("set %s of %s: %s", strings.Join(props, " "), unit, out)
	}
	return nil
}

// share is what a unit is guaranteed: memory in MiB on a machine with 4 GiB
// (less on smaller ones), and its weight for the CPU, where others have 100.
type share struct {
	unit   string
	memory uint64
	cpu    int
}

// essentials are what an owner needs to get in and see what is going on.
// "" is Boatyard's own unit.
var essentials = []share{
	{"", 128, 1000},
	{"ssh.service", 24, 1000},
	{"sshd.service", 24, 1000},
	{"systemd-logind.service", 8, 1000},
	{"dbus.service", 8, 1000},
	{"systemd-networkd.service", 8, 500},
	{"systemd-resolved.service", 8, 500},
	{"systemd-journald.service", 16, 300},
	{"tailscaled.service", 48, 1000},
	{"docker.service", 96, 300},
	{"containerd.service", 48, 300},
}

// ProxyMemory is what the proxy's container is guaranteed, in bytes.
func ProxyMemory() int64 { return int64(scaled(96, Memory())) }

// ProxyShares is the proxy's CPU weight, in Docker's unit (others have 1024).
const ProxyShares = 8192

// scaled turns MiB on a 4 GiB machine into bytes on one with total.
func scaled(mib, total uint64) uint64 {
	const full = 4 << 30
	n := mib << 20
	if total < full {
		n = uint64(float64(n) * max(float64(total)/full, 0.25))
	}
	return n
}

// ownUnit is the systemd service this process belongs to, or "".
func ownUnit() string {
	b, _ := os.ReadFile("/proc/self/cgroup")
	return unitOf(string(b))
}

func unitOf(cgroup string) string {
	for line := range strings.Lines(cgroup) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::/system.slice/"); ok && strings.HasSuffix(p, ".service") && !strings.Contains(p, "/") {
			return p
		}
	}
	return ""
}

// Protect keeps CPU and memory for the essentials: whatever else runs, their
// programs stay in memory and their turn comes soon. What they don't use,
// others may. It changes nothing on the disk and restarts nothing.
func Protect(ctx context.Context, log *slog.Logger) {
	if os.Geteuid() != 0 || !systemd() {
		log.Info("the server's essentials get no memory of their own: that needs root and systemd")
		return
	}
	// If the kernel must end a program for lack of memory: not this one.
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("-500"), 0)
	if _, err := os.Stat(filepath.Join(cgroupRoot, "system.slice", "memory.min")); err != nil {
		log.Info("the server's essentials get no memory of their own: that needs control groups v2")
		return
	}
	total := Memory()
	sum := uint64(ProxyMemory())
	var failed []string
	for _, s := range essentials {
		unit := s.unit
		if unit == "" {
			if unit = ownUnit(); unit == "" {
				continue
			}
		} else if _, err := os.Stat(filepath.Join(cgroupRoot, "system.slice", unit)); err != nil {
			continue // not here, or not running
		}
		n := scaled(s.memory, total)
		if err := setProperty(ctx, unit, fmt.Sprintf("MemoryMin=%d", n), fmt.Sprintf("CPUWeight=%d", s.cpu)); err != nil {
			failed = append(failed, err.Error())
			continue
		}
		sum += n
	}
	// A group's guarantee counts only as far as the one it is in has one.
	// user.slice is where the commands of whoever signs in run.
	for _, s := range []struct {
		unit  string
		props []string
	}{
		{"system.slice", []string{fmt.Sprintf("MemoryMin=%d", sum), fmt.Sprintf("MemoryLow=%d", sum)}},
		{"user.slice", []string{fmt.Sprintf("MemoryMin=%d", scaled(96, total)), "CPUWeight=500"}},
		{"init.scope", []string{fmt.Sprintf("MemoryMin=%d", scaled(32, total)), "CPUWeight=500"}},
	} {
		if err := setProperty(ctx, s.unit, s.props...); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) > 0 {
		log.Warn("some of the server's essentials get no memory or CPU of their own", "err", strings.Join(failed, "; "))
		return
	}
	log.Info("memory and CPU kept for SSH, Docker, the proxy and Boatyard", "memory", fmt.Sprintf("%d MiB", sum>>20))
}
