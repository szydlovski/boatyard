package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/load"
	"boatyard/internal/ops"
	"boatyard/internal/spec"
)

// What a restore is asked before it starts, so that it doesn't find out
// halfway that the server can't take it: is there disk and memory for this
// backup? And while a database loads, the disk is watched all the same: what
// a backup takes is only known about, and others write too. A disk that is
// full takes every database on it down.

type restoreSizeKey struct{}

// RestoringSize tells the restores under ctx about how many bytes the backup
// takes once it is restored.
func RestoringSize(ctx context.Context, n int64) context.Context {
	return context.WithValue(ctx, restoreSizeKey{}, n)
}

func restoringSize(ctx context.Context) int64 {
	n, _ := ctx.Value(restoreSizeKey{}).(int64)
	return n
}

// restoreFloor stays free on a disk while a database is loaded onto it.
var restoreFloor int64 = 256 << 20

// drillFloor is more: a drill can wait for a day with more room.
const drillFloor = 1 << 30

// dbSpace is the server of a database, as far as room on its disk goes.
type dbSpace interface {
	// space is what db takes (0: there is no such database) and where the
	// server keeps its data.
	space(ctx context.Context, db string) (size int64, dir string, err error)
	// has reports whether there is a database db.
	has(ctx context.Context, db string) (bool, error)
	drop(ctx context.Context, db string) error
}

func (p pgReplace) space(ctx context.Context, db string) (int64, string, error) {
	p.db = db
	out, err := p.sql(ctx, "template1", `SELECT coalesce((SELECT pg_database_size(oid) FROM pg_database WHERE datname = :'d'), 0); SHOW data_directory;`)
	if err != nil {
		return 0, "", err
	}
	size, dir, _ := strings.Cut(out, "\n")
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("size of %s: unexpected answer %q", db, size)
	}
	return n, strings.TrimSpace(dir), nil
}

func (p pgReplace) has(ctx context.Context, db string) (bool, error) {
	p.db = db
	out, err := p.sql(ctx, "template1", `SELECT count(*) FROM pg_database WHERE datname = :'d';`)
	return out != "0", err
}

func (s *mysqlSide) space(ctx context.Context, db string) (int64, string, error) {
	out, err := s.sql(ctx, `SELECT COALESCE(SUM(DATA_LENGTH + INDEX_LENGTH), 0), @@datadir FROM information_schema.TABLES WHERE TABLE_SCHEMA = `+sqlString(db)+`;`)
	if err != nil {
		return 0, "", err
	}
	size, dir, _ := strings.Cut(out, "\t")
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("size of %s: unexpected answer %q", db, out)
	}
	return n, dir, nil
}

func (s *mysqlSide) has(ctx context.Context, db string) (bool, error) {
	out, err := s.sql(ctx, `SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = `+sqlString(db)+`;`)
	return out != "0", err
}

func (s *mongoSide) space(ctx context.Context, db string) (int64, string, error) {
	out, err := s.eval(ctx, db, `print(Math.ceil(db.getSiblingDB(process.env.PFY_D).stats().totalSize || 0))`)
	if err != nil {
		return 0, "", err
	}
	n, err := strconv.ParseInt(out, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("size of %s: unexpected answer %q", db, out)
	}
	return n, "/data/db", nil
}

func (s *mongoSide) has(ctx context.Context, db string) (bool, error) {
	n, err := s.tables(ctx, db)
	return n > 0, err
}

// dbSide is the server that holds the databases of d. ctx is for commands on
// it, and ctr is its container.
func (e *Engine) dbSide(ctx context.Context, serviceID string, d *spec.DB, log io.Writer) (x *Engine, cctx context.Context, ctr string, s dbSpace, err error) {
	if d == nil {
		return nil, ctx, "", nil, errors.New("no database settings")
	}
	if d.Shared {
		pw, err := e.main.sharedAdminPassword(ctx)
		if err != nil {
			return nil, ctx, "", nil, err
		}
		return e.main, ctx, SharedPGName, pgReplace{ctr: SharedPGName, log: log,
			env: map[string]string{"PGUSER": "postgres", "PGPASSWORD": pw, "PGHOST": "127.0.0.1"}}, nil
	}
	owner, _, _ := strings.Cut(serviceID, "/")
	if x, cctx, err = e.atCLI(ctx, owner); err != nil {
		return nil, ctx, "", nil, err
	}
	if ctr, err = x.pgContainer(cctx, serviceID); err != nil {
		return nil, ctx, "", nil, err
	}
	switch d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		s = &mysqlSide{ctr: ctr, d: d, log: log}
	case spec.EngineMongo:
		s = &mongoSide{ctr: ctr, d: d, log: log}
	case spec.EngineRedis:
		return nil, ctx, "", nil, errors.New("redis has no databases to restore into")
	default:
		s = pgReplace{ctr: ctr, log: log, env: map[string]string{"PGUSER": d.User}}
	}
	return x, cctx, ctr, s, nil
}

// DatabaseSize is about how much disk a database takes, its indexes included.
func (e *Engine) DatabaseSize(ctx context.Context, serviceID string, d *spec.DB, db string) (int64, error) {
	_, ctx, _, s, err := e.dbSide(ctx, serviceID, d, io.Discard)
	if err != nil {
		return 0, err
	}
	n, _, err := s.space(ctx, db)
	return n, err
}

// CheckRestore fails when a backup surely can't be restored into database db:
// nothing has been downloaded or changed by then. RestoringSize says how big
// it is. over: what is there now may be given up to make room.
func (e *Engine) CheckRestore(ctx context.Context, rep *ops.Reporter, serviceID string, d *spec.DB, db string, over bool) error {
	x, ctx, ctr, s, err := e.dbSide(ctx, serviceID, d, io.Discard)
	if err != nil {
		return err
	}
	if err := x.waitForMemory(ctx, rep); err != nil {
		return err
	}
	size, dir, err := s.space(ctx, db)
	if err != nil {
		return err
	}
	need := restoringSize(ctx)
	if over {
		need -= size
	}
	if need <= 0 {
		return nil // the restore itself looks at the size of what is there
	}
	return roomFor(ctx, ctr, dir, need)
}

// CheckRoom fails when a backup's files don't fit on the disk of a service's
// server, or that is short of memory.
func (e *Engine) CheckRoom(ctx context.Context, rep *ops.Reporter, serviceID string) error {
	x, ctx, err := e.atCLI(ctx, serviceID)
	if err != nil {
		return err
	}
	if err := x.waitForMemory(ctx, rep); err != nil {
		return err
	}
	n := restoringSize(ctx)
	if n == 0 {
		return nil
	}
	if err := x.volumeHelper(ctx); err != nil {
		return err
	}
	free, err := diskFree(ctx)
	if err != nil {
		return nil // the restore itself will tell
	}
	if need := n + n/10 + restoreFloor; free < need {
		return fmt.Errorf("%w: it needs about %s, and %s are free", ErrNoRoom, humanBytes(need), humanBytes(free))
	}
	return nil
}

// memoryPatience is how long a restore someone asked for waits for memory.
var memoryPatience = 2 * time.Minute

// waitForMemory waits until this server has some memory to spare, and fails
// when it doesn't get any. Of other servers it knows nothing.
func (e *Engine) waitForMemory(ctx context.Context, rep *ops.Reporter) error {
	if e.Remote() {
		return nil
	}
	told := false
	for end := time.Now().Add(memoryPatience); ; {
		need, free := load.RestoreRoom()
		if free == 0 || free >= need {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("the server is short of memory: a restore needs about %s, and %s are free. Stop something that can wait, then try again", humanBytes(int64(need)), humanBytes(int64(free)))
		}
		if !told && rep != nil {
			told = true
			rep.Logf("waiting for memory: %s are free, and a restore needs about %s", humanBytes(int64(free)), humanBytes(int64(need)))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// watchRoom is ctx until the disk where dir is in ctr is about to be full.
// The cause is ErrNoRoom then.
func watchRoom(ctx context.Context, ctr, dir string) (context.Context, func()) {
	return untilFull(ctx, restoreFloor, func(ctx context.Context) (int64, bool) { return freeIn(ctx, ctr, dir) }, func(free int64) error {
		return fmt.Errorf("%w: the restore was ended with %s left, before the disk was full", ErrNoRoom, humanBytes(free))
	})
}

// roomEvery is how often a disk is looked at while something loads.
var roomEvery = 3 * time.Second

func untilFull(ctx context.Context, floor int64, free func(context.Context) (int64, bool), why func(free int64) error) (context.Context, func()) {
	run, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(roomEvery)
		defer t.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-t.C:
				if n, ok := free(run); ok && n < floor {
					cancel(why(n))
					return
				}
			}
		}
	}()
	return run, func() { cancel(nil) }
}

// ownCause is why Boatyard itself ended what ran under ctx, or nil.
func ownCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, errDrillGone) || errors.Is(cause, ErrNoRoom) || errors.Is(cause, ErrDrillDisk) {
		return cause
	}
	return nil
}

// RestoreNew loads a dump into a database that doesn't exist yet, and leaves
// none behind when that fails.
func (e *Engine) RestoreNew(ctx context.Context, serviceID string, d *spec.DB, db string, r io.Reader, log io.Writer) error {
	x, cctx, ctr, s, err := e.dbSide(ctx, serviceID, d, log)
	if err != nil {
		return err
	}
	if there, err := s.has(cctx, db); err != nil {
		return err
	} else if there {
		return fmt.Errorf("there is a database %s already", db)
	}
	_, dir, err := s.space(cctx, db)
	if err != nil {
		return err
	}
	run, done := watchRoom(cctx, ctr, dir)
	defer done()
	if !d.Shared {
		e = x
	}
	if err = e.RestoreDatabase(run, serviceID, d, db, true, r, log); err == nil {
		return nil
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(cctx), time.Minute)
	defer cancel()
	if there, herr := s.has(dctx, db); herr == nil && !there {
		return err
	}
	if derr := s.drop(dctx, db); derr != nil {
		return fmt.Errorf("%w; %s is incomplete and could not be removed: %w", err, db, derr)
	}
	return fmt.Errorf("%w; %s was removed again", err, db)
}

// ErrDrillDisk: there is too little disk to try a backup. That says nothing
// about the backup.
var ErrDrillDisk = errors.New("this server has too little free disk space to try this backup")

// DrillRoom fails with ErrDrillDisk when a backup that takes n bytes restored
// can't be tried here without the disk getting tight. db: it is a database.
func (e *Engine) DrillRoom(ctx context.Context, n int64, db bool) error {
	free, ok := e.drillFree(ctx)
	if !ok {
		return nil
	}
	return drillFits(free, n, db)
}

func drillFits(free, n int64, db bool) error {
	need := n + n/5 + drillFloor
	if db {
		need += min(n, 1<<30) // its write-ahead log
	}
	if free < need {
		return fmt.Errorf("%w: it needs about %s, and %s are free", ErrDrillDisk, humanBytes(need), humanBytes(free))
	}
	return nil
}

// drillFree is the space left on the disk with this server's containers.
func (e *Engine) drillFree(ctx context.Context) (int64, bool) {
	used, total, ok := e.main.diskSpace(ctx)
	return int64(total - used), ok
}

// drillWatch is ctx until a drill has left too little of the disk.
func (e *Engine) drillWatch(ctx context.Context) (context.Context, func()) {
	return untilFull(ctx, drillFloor/2, e.drillFree, func(free int64) error {
		return fmt.Errorf("%w: it was ended with %s left", ErrDrillDisk, humanBytes(free))
	})
}
