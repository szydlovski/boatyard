//go:build !windows

package oldname

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/moby/moby/client"
)

// Move takes a server that was set up as Passify over to the name Boatyard,
// once, before anything else runs: its containers, Boatyard's own volumes and
// networks, image names, folders, settings, database, firewall rules and
// service. Volumes and folders are renamed on the disk, never copied. The
// data of apps stays where it is; their containers are made again with the
// same settings.
//
// Nothing old is thrown away before everything new runs. When a step fails,
// or the power does, the server goes back to how it was and to the version it
// had. A small file next to the folders says how far it got.
//
// It goes once every server has moved.

// layout is where things are; tests put it elsewhere.
type layout struct {
	root    string // "" but for tests
	journal string
	system  func(args ...string) error // systemctl
}

func (l layout) p(s string) string { return l.root + s }

const (
	oldDir, newDir = "/opt/passify", "/opt/boatyard"
	oldEtc, newEtc = "/etc/passify", "/etc/boatyard"
	units          = "/etc/systemd/system/"
)

func realLayout() layout {
	return layout{journal: "/opt/boatyard-move.json", system: func(args ...string) error {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}}
}

// journal is what is needed to go back, or to finish.
type journal struct {
	Done       bool       `json:"done"` // everything new runs; only cleaning up is left
	Containers []oldCtr   `json:"containers,omitempty"`
	Volumes    []oldNew   `json:"volumes,omitempty"`
	Networks   []oldNew   `json:"networks,omitempty"`
	Images     []oldNew   `json:"images,omitempty"`
	At         *time.Time `json:"at,omitempty"`
}

type oldNew struct{ Old, New string }

type oldCtr struct {
	ID      string
	Name    string
	Running bool
	Steady  bool // it ran without starting over
	Healthy bool // by its own check
	Started string
}

func (l layout) load() (*journal, error) {
	b, err := os.ReadFile(l.p(l.journal))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j := &journal{}
	return j, json.Unmarshal(b, j)
}

// save has the journal on the disk before the step it tells about.
func (l layout) save(j *journal) error {
	b, _ := json.MarshalIndent(j, "", "  ")
	p := l.p(l.journal)
	f, err := os.OpenFile(p+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(p+".tmp", p); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// Move reports whether this process is to end now, because the service under
// the other name takes over.
func Move(log *slog.Logger) (bool, error) {
	l := realLayout()
	if waited, err := lock("/run/boatyard-move.lock"); err != nil {
		return false, err
	} else if waited {
		// The other one finished it, and the program may be another by now:
		// systemd starts it again.
		return true, nil
	}
	defer unlock()
	j, err := l.load()
	if err != nil {
		return false, fmt.Errorf("read %s: %w", l.journal, err)
	}
	if exe, _ := os.Executable(); j == nil && filepath.Dir(exe) != oldDir {
		return false, nil // a server that has moved, or was never called Passify
	}
	if j == nil && !exists(oldDir+"/data/passify.db") {
		return false, nil
	}
	dc, err := client.New(client.FromEnv)
	if err != nil {
		return false, err
	}
	defer dc.Close()
	m := &mover{layout: l, docker: dc, log: log}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	if j != nil && j.Done {
		m.j = j
		m.clean(ctx)
		return m.handOver("boatyard", "passify")
	}
	if j == nil {
		m.j = &journal{}
		log.Info("this server moves to the name Boatyard; apps are away for a moment")
		began := time.Now()
		if err = m.run(ctx); err == nil {
			log.Info("moved to the name Boatyard", "took", time.Since(began).Round(time.Second))
			m.clean(ctx)
			return m.handOver("boatyard", "passify")
		}
		log.Error("moving to the name Boatyard failed; going back", "err", err)
	} else {
		m.j = j
		log.Warn("moving to the name Boatyard was cut short; going back")
	}
	bctx, cancel2 := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel2()
	if uerr := m.undo(bctx); uerr != nil {
		// Tried again at the next start, which systemd sees to.
		return false, errors.Join(err, fmt.Errorf("going back: %w", uerr))
	}
	log.Info("back to how it was; the version from before starts now")
	return m.handOver("passify", "boatyard")
}

var held *os.File

// lock lets one process move at a time: after a power cut both services may
// start. It says whether it had to wait.
func lock(p string) (waited bool, err error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
		return false, nil // not root: nothing it could move
	}
	if err != nil {
		return false, err
	}
	held = f
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		return false, nil
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return false, err
	}
	return true, nil
}

func unlock() {
	if held != nil {
		_ = held.Close()
		held = nil
	}
}

// handOver starts one service and has systemd end the other, which is the one
// this process may belong to.
func (m *mover) handOver(to, from string) (bool, error) {
	unlock()
	if err := m.system("daemon-reload"); err != nil {
		return false, err
	}
	_ = m.system("reset-failed", to+".service")
	if strings.TrimSpace(ownUnit()) == to+".service" {
		if to == "boatyard" {
			return false, nil // already the right one: go on
		}
		return true, nil // the program was changed back; systemd starts it again
	}
	sig, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := m.system("start", "--no-block", to+".service"); err != nil {
		return false, err
	}
	_ = m.system("stop", "--no-block", from+".service")
	select {
	case <-sig.Done():
	case <-time.After(15 * time.Second):
	}
	return true, nil
}

// ownUnit is the systemd unit this process runs in.
func ownUnit() string {
	b, _ := os.ReadFile("/proc/self/cgroup")
	for _, l := range strings.Split(string(b), "\n") {
		if u := filepath.Base(l); strings.HasSuffix(u, ".service") {
			return u
		}
	}
	return ""
}

// Unmoved says why a server can't start on data that Move left where it was,
// such as a folder of its own choosing. It would come up empty otherwise.
func Unmoved(data string) error {
	if exists(filepath.Join(data, "passify.db")) && !exists(filepath.Join(data, "boatyard.db")) {
		return fmt.Errorf("%s holds a server from before the name Boatyard that this version can't move: only one installed in %s is", data, oldDir)
	}
	return nil
}
