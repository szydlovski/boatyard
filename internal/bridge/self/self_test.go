package self

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// machine is a data directory in which versions are started by hand.
type machine struct {
	*testing.T
	data    string
	started []string // what the installed binary, or a version, started
	cannot  bool     // starting anything fails
}

// boot is a start of the binary with that version, by the service (by "") or
// by the installed one.
func (m *machine) boot(version, by string) *Self {
	m.Setenv(startedBy, by)
	m.started = nil
	s := &Self{data: m.data, version: version, installed: "/installed", log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.exec = func(path string, _, env []string) error {
		if m.cannot {
			return errors.New("exec format error")
		}
		m.started = append(m.started, filepath.Base(filepath.Dir(path)))
		return errors.New("a test goes on")
	}
	s.start()
	return s
}

func (m *machine) db(content string) {
	m.Helper()
	if err := os.WriteFile(filepath.Join(m.data, "bridge.db"), []byte(content), 0o600); err != nil {
		m.Fatal(err)
	}
}

func (m *machine) hasDB(want string) {
	m.Helper()
	if b, _ := os.ReadFile(filepath.Join(m.data, "bridge.db")); string(b) != want {
		m.Errorf("the database holds %q, want %q", b, want)
	}
}

func (m *machine) put(s *Self, version string) {
	m.Helper()
	bin := "#!/bin/sh\necho " + version + "\n"
	h := sha256.Sum256([]byte(bin))
	if err := s.Put(context.Background(), version, strings.NewReader(bin), hex.EncodeToString(h[:])); err != nil {
		m.Fatal(err)
	}
}

// tried is the state after the installed binary started version and died with
// it, as an exec does.
func (m *machine) tried(version, current string) {
	m.Helper()
	s := &Self{data: m.data, version: "0.1.0", log: slog.Default()}
	if err := s.keep(); err != nil {
		m.Fatal(err)
	}
	if err := s.write(state{Current: current, Next: version, Tried: true}); err != nil {
		m.Fatal(err)
	}
}

func quick(t *testing.T) {
	p, s := patience, steady
	patience, steady = 100*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { patience, steady = p, s })
}

func TestUpdate(t *testing.T) {
	quick(t)
	m := &machine{T: t, data: t.TempDir()}
	s := m.boot("0.1.0", "")
	if len(m.started) != 0 || s.Can() != nil {
		t.Fatalf("a new install started %v, can: %v", m.started, s.Can())
	}
	m.db("old")
	m.put(s, "0.2.0")
	m.tried("0.2.0", "")

	next := m.boot("0.2.0", "/installed")
	if !next.Trial() || next.Can() == nil {
		t.Error("the new version doesn't know that it has to prove itself")
	}
	m.db("new")
	next.Prove(context.Background(), func(context.Context) error { return nil })
	if next.Trial() || next.Failed() != nil || next.Can() != nil {
		t.Errorf("it answered, but: trial %v, failed %v, can %v", next.Trial(), next.Failed(), next.Can())
	}
	m.hasDB("new")
	if _, err := os.Stat(next.before()); err == nil {
		t.Error("the copy of the database is still there")
	}

	// From now on the installed one starts it, unless it is newer itself.
	m.boot("0.1.0", "")
	if len(m.started) != 1 || m.started[0] != "0.2.0" {
		t.Errorf("started %v", m.started)
	}
	m.boot("0.3.0", "")
	if len(m.started) != 0 {
		t.Errorf("a newer installed one started %v", m.started)
	}
}

func TestUpdateThatDoesNotStart(t *testing.T) {
	quick(t)
	for name, die := range map[string]func(*Self){
		"it crashed":  func(*Self) {},
		"it said why": func(s *Self) { s.Fail(errors.New("no such table")) },
		"it was silent": func(s *Self) {
			s.Prove(context.Background(), func(context.Context) error { return errors.New("refused") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := &machine{T: t, data: t.TempDir()}
			s := m.boot("0.1.0", "")
			m.put(s, "0.2.0")
			m.tried("0.2.0", "")
			m.boot("0.2.0", "/installed").Prove(context.Background(), func(context.Context) error { return nil })

			m.db("old")
			m.put(m.boot("0.2.0", "/installed"), "0.3.0")
			m.tried("0.3.0", "0.2.0")
			next := m.boot("0.3.0", "/installed")
			next.exec = func(string, []string, []string) error { return nil }
			m.db("changed by 0.3.0")
			die(next)

			back := m.boot("0.1.0", "")
			if len(m.started) != 1 || m.started[0] != "0.2.0" {
				t.Errorf("started %v, not the version before it", m.started)
			}
			m.hasDB("old")
			f := back.Failed()
			if f == nil || f.Version != "0.3.0" || f.Error == "" {
				t.Errorf("failed = %+v", f)
			}
			if name == "it said why" && f.Error != "no such table" {
				t.Errorf("it doesn't say why: %q", f.Error)
			}
			if _, err := os.Stat(back.bin("0.3.0")); err == nil {
				t.Error("the version that failed is still there")
			}
		})
	}
}

func TestVersionThatCannotBeStarted(t *testing.T) {
	m := &machine{T: t, data: t.TempDir()}
	m.put(m.boot("0.1.0", ""), "0.2.0")
	m.cannot = true
	s := m.boot("0.1.0", "")
	if f := s.Failed(); f == nil || !strings.Contains(f.Error, "exec format") {
		t.Errorf("failed = %+v", f)
	}
}

func TestPutRefuses(t *testing.T) {
	m := &machine{T: t, data: t.TempDir()}
	s := m.boot("0.1.0", "")
	sum := func(b string) string { h := sha256.Sum256([]byte(b)); return hex.EncodeToString(h[:]) }
	other := "#!/bin/sh\necho 0.5.0\n"
	for name, c := range map[string]struct{ version, body, sum string }{
		"another checksum": {"0.2.0", other, sum("x")},
		"another version":  {"0.2.0", other, sum(other)},
		"not a program":    {"0.2.0", "hello", sum("hello")},
		"a path":           {"../0.2.0", other, sum(other)},
	} {
		if err := s.Put(context.Background(), c.version, strings.NewReader(c.body), c.sum); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir(), "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Whoever can write to the directory decides what runs, so root must not
// follow another user's.
func TestOthersCannotChooseWhatRuns(t *testing.T) {
	m := &machine{T: t, data: t.TempDir()}
	m.put(m.boot("0.1.0", ""), "0.2.0")
	if err := os.Chmod(filepath.Join(m.data, "update"), 0o777); err != nil {
		t.Fatal(err)
	}
	if s := m.boot("0.1.0", ""); len(m.started) != 0 || s.Can() == nil {
		t.Errorf("started %v from a directory that anyone can write to", m.started)
	}
}
