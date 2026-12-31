package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"boatyard/internal/s3"
	"boatyard/internal/spec"
	"boatyard/internal/sqlitefile"
	"boatyard/internal/store"
)

// Before a restore overwrites something, what is there now is saved like a
// backup of its own: encrypted, read back, listed with the others. Restoring
// that one undoes the restore. It stays on this server only, for a week.

// SafetyFor is how long what a restore replaced is kept.
const SafetyFor = 7 * 24 * time.Hour

// ErrNothingThere means that there is nothing a restore would replace.
var ErrNothingThere = errors.New("there is nothing to keep")

// beforeRestore is the trigger of such a run, shown where a person's name
// stands otherwise.
const beforeRestore = "restore"

// safetyRoom is what a safety copy leaves free on Boatyard's disk.
const safetyRoom = 1 << 30

// roomWriter fails before the disk is full: Boatyard itself lives on it.
type roomWriter struct {
	w    io.Writer
	dir  string
	left int64 // until free space is looked at again
}

func (r *roomWriter) Write(p []byte) (int, error) {
	if r.left -= int64(len(p)); r.left < 0 {
		if free, ok := freeSpace(r.dir); ok && free < safetyRoom {
			return 0, errors.New("not enough free disk space on Boatyard's server for a copy of what is there now")
		}
		r.left = 64 << 20
	}
	return r.w.Write(p)
}

// RoomToSave fails when a copy of what a restore replaces surely doesn't fit
// on Boatyard's disk, going by the backup's own size: some restores can only
// make that copy when the backup is in place already.
func (m *Manager) RoomToSave(ctx context.Context, run, file string) error {
	it := m.itemOf(ctx, run, file)
	if it == nil {
		return nil // the restore itself tells
	}
	free, ok := freeSpace(m.dataDir)
	if need := it.Size + safetyRoom; ok && free < uint64(need) {
		return fmt.Errorf("not enough free disk space on Boatyard's server for a copy of what is there now: it needs about %d MiB, and %d are free", need>>20, free>>20)
	}
	return nil
}

func (m *Manager) itemOf(ctx context.Context, run, file string) *Item {
	r, err := m.st.BackupRun(ctx, string(Apps), run)
	if err != nil {
		return nil
	}
	var x Run
	if json.Unmarshal(r, &x) != nil {
		return nil
	}
	return x.item(file)
}

// RestoredSize is how much disk an app backup takes at least once it is
// restored; 0 when the history doesn't know the file.
func (m *Manager) RestoredSize(ctx context.Context, run, file string) int64 {
	it := m.itemOf(ctx, run, file)
	if it == nil {
		return 0
	}
	return cmp.Or(it.Unpacked, it.Size)
}

// Opener reads a backup again from its start.
type Opener func() (io.ReadCloser, error)

func (m *Manager) opener(ctx context.Context, r *Run, name string) Opener {
	if r == nil {
		return nil
	}
	return func() (io.ReadCloser, error) {
		rc, _, err := m.OpenFrom(ctx, r.Kind, r.ID, name, "local")
		return rc, err
	}
}

func targetOf(s store.Service) string { return s.Project + "." + s.Environment + "." + s.Name }

// SaveDatabase saves database name of s, which a restore replaces. The dump
// helpers know it as where, with d as its settings.
func (m *Manager) SaveDatabase(ctx context.Context, s store.Service, name, where string, d *spec.DB, dump func(io.Writer) error) (Opener, error) {
	it := Item{ServiceID: s.ID, Service: targetOf(s), Database: name}
	it.Kind, it.Name = d.Dump(it.Service, strings.ReplaceAll(name, "/", "."))
	it.Unpacked = m.databaseSize(ctx, where, d, strings.TrimPrefix(name[strings.LastIndex(name, "/")+1:], "/"))
	r, err := m.SaveReplaced(ctx, it, beforeRestore, dump, func(rd io.Reader) error { return m.eng.VerifyDatabaseDump(ctx, where, d, rd) })
	return m.opener(ctx, r, it.Name), err
}

// SaveVolume saves a volume of s, dv in Docker.
func (m *Manager) SaveVolume(ctx context.Context, s store.Service, name, dv string) (Opener, error) {
	it := Item{Kind: "volume", ServiceID: s.ID, Service: targetOf(s), Volume: name}
	it.Name = volumeFile(it.Service, name)
	r, err := m.SaveReplaced(ctx, it, beforeRestore, func(w io.Writer) error {
		if has, err := m.eng.VolumeHas(ctx, s.ID, dv, ""); err != nil {
			return err
		} else if !has {
			return ErrNothingThere
		}
		return m.eng.DumpVolume(ctx, s.ID, dv, w)
	}, verifyTarGz)
	return m.opener(ctx, r, it.Name), err
}

// SaveSQLite saves a SQLite file, name in a policy and file in dv.
func (m *Manager) SaveSQLite(ctx context.Context, s store.Service, name, dv, file string) (Opener, error) {
	it := Item{Kind: "sqlite", ServiceID: s.ID, Service: targetOf(s), Database: name}
	it.Name = sqliteName(it.Service, name)
	r, err := m.SaveReplaced(ctx, it, beforeRestore, func(w io.Writer) error {
		if has, err := m.eng.VolumeHas(ctx, s.ID, dv, file); err != nil {
			return err
		} else if !has {
			return ErrNothingThere
		}
		return m.eng.DumpSQLite(ctx, s.ID, dv, file, w)
	}, func(rd io.Reader) error {
		_, err := sqlitefile.Check(ctx, rd, m.tmpDir())
		return err
	})
	return m.opener(ctx, r, it.Name), err
}

// SaveBucket saves a bucket's files.
func (m *Manager) SaveBucket(ctx context.Context, s store.Service, b *spec.Bucket) (Opener, error) {
	it := Item{Kind: "bucket", ServiceID: s.ID, Service: targetOf(s)}
	it.Name = "bk-" + it.Service + ".tar.gz.pfyb"
	r, err := m.SaveReplaced(ctx, it, beforeRestore, func(w io.Writer) error { return m.eng.DumpBucket(ctx, s.ID, b, w) },
		func(rd io.Reader) error {
			_, err := s3.Check(rd)
			return err
		})
	return m.opener(ctx, r, it.Name), err
}

// SaveReplaced saves what a restore is about to replace, as it. A nil run
// without an error means there was nothing to save.
func (m *Manager) SaveReplaced(ctx context.Context, it Item, trigger string, write func(io.Writer) error, verify func(io.Reader) error) (*Run, error) {
	r, err := m.beginSafety(trigger, it)
	if err != nil {
		return nil, err
	}
	keep := context.WithoutCancel(ctx)
	drop := func() {
		_ = os.RemoveAll(m.runDir(r.Kind, r.ID))
		if err := m.st.DeleteBackupRun(keep, string(r.Kind), r.ID); err != nil {
			m.log.Error("backup history", "err", err)
		}
	}
	dir := m.runDir(r.Kind, r.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		drop()
		return nil, err
	}
	nothing := false
	m.makeItem(&it, filepath.Join(dir, it.Name), func(w io.Writer) error {
		err := write(&roomWriter{w: w, dir: dir})
		nothing = errors.Is(err, ErrNothingThere)
		return err
	}, verify)
	if nothing {
		drop()
		return nil, nil
	}
	if it.Error != "" {
		drop()
		return nil, errors.New(m.explain(it.Error))
	}
	r.Items = []Item{it}
	r.settle()
	r.FinishedAt = time.Now().UTC()
	r.Local = true
	m.saveRun(keep, r)
	return &r, nil
}

// beginSafety takes a run id and notes the run in one go: it may run next
// to a backup, which counts its ids the same way.
func (m *Manager) beginSafety(trigger string, it Item) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx := context.Background()
	for at := time.Now().UTC(); ; at = at.Add(time.Second) {
		id := at.Format(runIDFormat)
		_, err := m.st.BackupRun(ctx, string(Apps), id)
		if err == nil || id == m.running[Apps] {
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return Run{}, fmt.Errorf("read the backup history: %w", err)
		}
		r := Run{ID: id, Kind: Apps, Trigger: trigger, State: "running", Safety: true, StartedAt: time.Now().UTC(), Items: []Item{}}
		m.saveRunLocked(ctx, r)
		return r, nil
	}
}

// dropSafety removes what restores replaced, once it is old enough.
func (m *Manager) dropSafety(now time.Time) {
	ctx := context.Background()
	runs, err := m.loadRuns(ctx, Apps, "", 0)
	if err != nil {
		m.log.Error("backup history", "err", err)
		return
	}
	for _, r := range runs {
		if !r.Safety || r.State == "running" || now.Sub(r.StartedAt) < SafetyFor {
			continue
		}
		if err := os.RemoveAll(m.runDir(Apps, r.ID)); err != nil {
			m.log.Error("remove what a restore replaced", "run", r.ID, "err", err)
			continue
		}
		if err := m.st.DeleteBackupRun(ctx, string(Apps), r.ID); err != nil {
			m.log.Error("backup history", "err", err)
		}
	}
}
