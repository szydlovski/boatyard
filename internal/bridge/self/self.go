// Package self lets Boatyard Bridge replace itself without root.
//
// The installed binary belongs to root and stays as it is. A newer version
// goes to the data directory, which belongs to the user Bridge runs as, and
// the installed one starts it: same process, same service. A version counts
// only once it has answered for a while. If it stops or stays silent before
// that, the next start puts the database back as it was and runs the version
// before it.
//
// <data>/update/ holds state.json, <version>/boatyard-bridge and, during a
// first start, before/ with the database from before it.
package self

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"boatyard/internal/changelog"
	"boatyard/internal/swapbin"
)

// startedBy names the installed binary to the version that it starts.
const startedBy = "BRIDGE_STARTED_BY"

// How long a new version has until it answers, and how long it must go on.
var (
	patience = 60 * time.Second
	steady   = 5 * time.Second
)

// Failure is an update that didn't work.
type Failure struct {
	Version string    `json:"version"`
	At      time.Time `json:"at"`
	Error   string    `json:"error"`
}

type state struct {
	// Current has proven itself; "" is the installed binary.
	Current string `json:"current,omitempty"`
	// Next is to be started for the first time, or was if Tried.
	Next   string   `json:"next,omitempty"`
	Tried  bool     `json:"tried,omitempty"`
	Why    string   `json:"why,omitempty"` // what Next said before it stopped
	Failed *Failure `json:"failed,omitempty"`
}

// Self is the running Bridge and what it may start next.
type Self struct {
	data      string
	version   string
	installed string // the binary that the service starts
	log       *slog.Logger
	exec      func(path string, args, env []string) error

	mu    sync.Mutex
	trial bool
	off   string // why it can't update itself
}

func (s *Self) dir() string { return filepath.Join(s.data, "update") }
func (s *Self) bin(version string) string {
	// Named after the program, which shows in ps. An installed binary from
	// before the name Boatyard looks for the old one.
	name := "boatyard-bridge"
	if filepath.Base(s.installed) != name {
		name = "passify-bridge"
	}
	return filepath.Join(s.dir(), version, name)
}
func (s *Self) before() string { return filepath.Join(s.dir(), "before") }

// Start continues as the version that should run. It returns when that is
// this one.
func Start(data, version string, log *slog.Logger) (*Self, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	s := &Self{data: data, version: version, installed: exe, log: log, exec: syscall.Exec}
	s.start()
	return s, nil
}

func (s *Self) start() {
	if err := s.mine(); err != nil {
		s.off = err.Error()
		s.log.Warn("Bridge can't update itself", "err", err)
		return
	}
	st, err := s.read()
	if err != nil {
		s.off = err.Error()
		s.log.Error("read what was updated; the installed version runs", "err", err)
		return
	}
	if by := os.Getenv(startedBy); by != "" {
		s.installed = by
		s.trial = st.Next == s.version && st.Tried
		return
	}
	if st.Next != "" && st.Tried {
		s.giveUp(&st)
	}
	if st.Next != "" {
		err := s.keep()
		if err == nil {
			st.Tried = true
			err = s.write(st)
		}
		if err == nil {
			s.log.Info("starting the new version", "version", st.Next)
			err = s.run(st.Next)
		}
		st.Why = err.Error() // it only returns when it couldn't
		s.giveUp(&st)
	}
	// Whoever installs a newer version by hand means that one.
	if st.Current != "" && !changelog.Newer(s.version, st.Current) {
		s.log.Error("start the updated version; the installed one runs", "version", st.Current, "err", s.run(st.Current))
	}
}

// mine checks that only the user it runs as can have put files there: root
// must never start what another user could write.
func (s *Self) mine() error {
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(s.dir())
	if err != nil {
		return err
	}
	if u, ok := fi.Sys().(*syscall.Stat_t); !ok || !fi.IsDir() || int(u.Uid) != os.Geteuid() || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s doesn't belong to the user it runs as", s.dir())
	}
	return nil
}

func (s *Self) run(version string) error {
	return s.exec(s.bin(version), os.Args, append(environ(), startedBy+"="+s.installed))
}

func environ() []string {
	var out []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, startedBy+"=") {
			out = append(out, e)
		}
	}
	return out
}

// giveUp goes back to what ran before Next.
func (s *Self) giveUp(st *state) {
	f := &Failure{Version: st.Next, At: time.Now().UTC(), Error: st.Why}
	if f.Error == "" {
		f.Error = "it stopped while starting"
	}
	if st.Tried {
		if err := s.putBack(); err != nil {
			s.log.Error("put the database back", "err", err)
		}
	}
	s.log.Error("the new version didn't start; the one before it runs again", "version", st.Next, "err", f.Error)
	*st = state{Current: st.Current, Failed: f}
	if err := s.write(*st); err != nil {
		s.log.Error("note the failed update", "err", err)
		return
	}
	s.tidy(*st)
}

// ---------- the new version's first start ----------

// Prove watches a version's first start: answers must succeed for a while,
// or the version before it comes back. Later starts need no proof.
func (s *Self) Prove(ctx context.Context, answers func(context.Context) error) {
	if !s.Trial() {
		return
	}
	began, since, err := time.Now(), time.Time{}, error(nil)
	for {
		if err = answers(ctx); err != nil {
			since = time.Time{}
		} else if since.IsZero() {
			since = time.Now()
		}
		if ctx.Err() != nil {
			return
		}
		if !since.IsZero() && time.Since(since) >= steady {
			break
		}
		if since.IsZero() && time.Since(began) >= patience {
			s.Fail(fmt.Errorf("it didn't answer within %s: %w", patience, err))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(steady / 10):
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := state{Current: s.version}
	if err := s.write(st); err != nil {
		s.log.Error("note that the update worked", "err", err)
		return
	}
	s.trial = false
	s.tidy(st)
	s.log.Info("the update worked", "version", s.version)
}

// Trial reports whether this version still has to prove itself.
func (s *Self) Trial() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trial
}

// Fail ends a first start: it notes why and starts the version before it.
func (s *Self) Fail(why error) {
	s.mu.Lock()
	st, err := s.read()
	if err == nil && s.trial {
		st.Why = why.Error()
		err = s.write(st)
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Error("note why the update failed", "err", err)
	}
	s.log.Error("this version doesn't start here", "err", why)
	if err := s.Again(); err != nil {
		s.log.Error("start again", "err", err)
		os.Exit(1) // the service starts it
	}
}

// Again starts Bridge anew in this process. It returns only on failure.
func (s *Self) Again() error { return s.exec(s.installed, os.Args, environ()) }

// ---------- installing ----------

// Can says why Bridge can't update itself, nil if it can.
func (s *Self) Can() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.off != "":
		return errors.New(s.off)
	case s.trial:
		return errors.New("the last update isn't finished yet")
	}
	return nil
}

// Failed is the last update, if it didn't work.
func (s *Self) Failed() *Failure {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.read()
	if err != nil {
		return nil
	}
	return st.Failed
}

// most is more than any Bridge weighs.
const most = 200 << 20

// Put stores body as version, to be run from the next start on. sum is its
// published SHA-256.
func (s *Self) Put(ctx context.Context, version string, body io.Reader, sum string) error {
	if !changelog.Released(version) {
		return fmt.Errorf("%q isn't a version", version)
	}
	if err := s.Can(); err != nil {
		return err
	}
	tmp := filepath.Join(s.dir(), "download")
	defer os.Remove(tmp)
	h := sha256.New()
	if err := save(tmp, io.TeeReader(io.LimitReader(body, most), h), 0o700); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, sum) {
		return errors.New("the download doesn't match its checksum")
	}
	got, err := swapbin.Version(ctx, tmp)
	if err != nil {
		return fmt.Errorf("the new version doesn't run here: %w", err)
	}
	if got != version {
		return fmt.Errorf("the download is version %q, not %s", got, version)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.read()
	if err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Dir(s.bin(version)), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := os.Rename(tmp, s.bin(version)); err != nil {
		return err
	}
	return s.write(state{Current: st.Current, Next: version})
}

// ---------- files ----------

func (s *Self) read() (state, error) {
	var st state
	b, err := os.ReadFile(filepath.Join(s.dir(), "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	return st, err
}

func (s *Self) write(st state) error {
	b, _ := json.MarshalIndent(st, "", "  ")
	path := filepath.Join(s.dir(), "state.json")
	if err := save(path+".new", strings.NewReader(string(b)+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// tidy removes the versions and the database that st has no use for.
func (s *Self) tidy(st state) {
	_ = os.RemoveAll(s.before())
	all, _ := filepath.Glob(s.bin("*"))
	for _, f := range all {
		if v := filepath.Base(filepath.Dir(f)); v != st.Current && v != st.Next {
			_ = os.RemoveAll(filepath.Dir(f))
		}
	}
}

// The database's files. Nothing has it open when they are copied.
var database = []string{"bridge.db", "bridge.db-wal"}

func (s *Self) keep() error {
	if err := os.RemoveAll(s.before()); err != nil {
		return err
	}
	if err := os.Mkdir(s.before(), 0o700); err != nil {
		return err
	}
	for _, f := range database {
		if err := copyFile(filepath.Join(s.data, f), filepath.Join(s.before(), f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("keep a copy of the database: %w", err)
		}
	}
	return nil
}

func (s *Self) putBack() error {
	if _, err := os.Stat(filepath.Join(s.before(), database[0])); err != nil {
		return err
	}
	// The copies first, so that a full disk changes nothing.
	for _, f := range database {
		if err := copyFile(filepath.Join(s.before(), f), filepath.Join(s.data, f+".back")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, f := range append([]string{"bridge.db-shm"}, database...) {
		path := filepath.Join(s.data, f)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(path+".back", path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFile(from, to string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	return save(to, f, 0o600)
}

// save writes a file and makes sure that it is on the disk.
func save(path string, r io.Reader, mode os.FileMode) error {
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
