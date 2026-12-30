package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"boatyard/internal/report"
	"boatyard/internal/secret"
	"boatyard/internal/settings"
)

// Store keeps everything in one SQLite file. Times are unix milliseconds,
// except in stats, where they are the instances' own unix seconds.
type Store struct {
	db  *sql.DB
	box *secret.Box
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS instances (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE,
  joined INTEGER NOT NULL, last_seen INTEGER NOT NULL, report TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS joins (hash TEXT PRIMARY KEY, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS stats (
  instance TEXT NOT NULL REFERENCES instances(id) ON DELETE CASCADE,
  server TEXT NOT NULL, t INTEGER NOT NULL,
  cpu REAL NOT NULL, load REAL NOT NULL, mem_used INTEGER NOT NULL, mem_total INTEGER NOT NULL,
  disk_used INTEGER NOT NULL, disk_total INTEGER NOT NULL, net_rx REAL NOT NULL, net_tx REAL NOT NULL,
  PRIMARY KEY(instance, server, t)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS stats_t ON stats(t);
CREATE TABLE IF NOT EXISTS alerts (
  instance TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, received INTEGER NOT NULL,
  kind TEXT NOT NULL, severity TEXT NOT NULL, title TEXT NOT NULL, message TEXT NOT NULL, link TEXT NOT NULL,
  via TEXT NOT NULL, state TEXT NOT NULL, channels TEXT NOT NULL DEFAULT '[]', error TEXT NOT NULL DEFAULT '',
  tries INTEGER NOT NULL DEFAULT 0, next INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(instance, id));
CREATE INDEX IF NOT EXISTS alerts_at ON alerts(at);
CREATE INDEX IF NOT EXISTS alerts_pending ON alerts(next) WHERE state='pending';
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY, hash TEXT NOT NULL UNIQUE, token_fp TEXT NOT NULL, who TEXT NOT NULL, method TEXT NOT NULL,
  role TEXT NOT NULL, ip TEXT NOT NULL, user_agent TEXT NOT NULL,
  created INTEGER NOT NULL, last_seen INTEGER NOT NULL, expires INTEGER NOT NULL);
`

// OpenStore opens the database at path, making it on the first run.
func OpenStore(path string, box *secret.Box) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=cache_size(-4000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer; keeps memory low too
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("open the database: %w", err)
	}
	return &Store{db: db, box: box}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func ms(t time.Time) int64 { return t.UnixMilli() }

func at(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// ---------- settings ----------

// Setting returns a named value, or settings.ErrNotFound.
func (s *Store) Setting(ctx context.Context, key string) ([]byte, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, settings.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.box.Unseal(v)
}

// SetSetting keeps a value sealed; nil deletes it.
func (s *Store) SetSetting(ctx context.Context, key string, value []byte) error {
	if value == nil {
		_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, key)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, s.box.Seal(value))
	return err
}

// ---------- instances ----------

type instanceRow struct {
	ID, Name, TokenHash string
	Joined, LastSeen    time.Time
	Report              *report.Report
}

func (s *Store) instances(ctx context.Context) ([]instanceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,token_hash,joined,last_seen,report FROM instances ORDER BY joined`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []instanceRow
	for rows.Next() {
		var r instanceRow
		var joined, seen int64
		var rep string
		if err := rows.Scan(&r.ID, &r.Name, &r.TokenHash, &joined, &seen, &rep); err != nil {
			return nil, err
		}
		r.Joined, r.LastSeen = at(joined), at(seen)
		if rep != "" {
			r.Report = &report.Report{}
			if err := json.Unmarshal([]byte(rep), r.Report); err != nil {
				return nil, fmt.Errorf("read the last report of %s: %w", r.ID, err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) addJoin(ctx context.Context, hash string, now, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM joins WHERE expires<=?`, ms(now)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO joins(hash,expires) VALUES(?,?)`, hash, ms(expires))
	return err
}

// join uses a join code up and adds the instance. false: no such code.
func (s *Store) join(ctx context.Context, codeHash string, r instanceRow) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // after Commit it does nothing
	res, err := tx.ExecContext(ctx, `DELETE FROM joins WHERE hash=? AND expires>?`, codeHash, ms(r.Joined))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO instances(id,name,token_hash,joined,last_seen) VALUES(?,?,?,?,?)`,
		r.ID, r.Name, r.TokenHash, ms(r.Joined), ms(r.LastSeen)); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// remove forgets an instance and what it told, except its alerts, which
// stay for their 90 days. Those not sent yet no longer are.
func (s *Store) remove(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // after Commit it does nothing
	if _, err := tx.ExecContext(ctx, `DELETE FROM instances WHERE id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE alerts SET state='failed', error='the instance was removed' WHERE instance=? AND state='pending'`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// saveReport stores a report with its alerts and history, all or nothing:
// the instance forgets what was accepted.
func (s *Store) saveReport(ctx context.Context, id string, now time.Time, r *report.Report, alerts []alertRow, stats []report.Stat) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // after Commit it does nothing
	res, err := tx.ExecContext(ctx, `UPDATE instances SET name=?, last_seen=?, report=? WHERE id=?`, r.Instance.Name, ms(now), string(b), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return settings.ErrNotFound
	}
	for _, a := range alerts {
		if err := putAlert(ctx, tx, a); err != nil {
			return err
		}
	}
	// Only keep stats for servers this instance actually reports, so a
	// forged flood of made-up server names can't pile up rows.
	known := map[string]bool{report.Main: true}
	for _, sv := range r.Servers {
		known[sv.ID] = true
	}
	for _, x := range stats {
		if !known[x.Server] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO stats(instance,server,t,cpu,load,mem_used,mem_total,disk_used,disk_total,net_rx,net_tx) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			id, x.Server, x.T, x.CPU, x.Load, int64(x.MemUsed), int64(x.MemTotal), int64(x.DiskUsed), int64(x.DiskTotal), x.NetRx, x.NetTx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// stats are the averages of a server over steps of step seconds. The disk
// is the fullest it was.
func (s *Store) stats(ctx context.Context, instance, server string, since time.Time, step int64) ([]report.Stat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT (t/?)*? AS s, avg(cpu), avg(load), avg(mem_used), max(mem_total), max(disk_used), max(disk_total), avg(net_rx), avg(net_tx)
		FROM stats WHERE instance=? AND server=? AND t>=? GROUP BY s ORDER BY s`, step, step, instance, server, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []report.Stat{}
	for rows.Next() {
		x := report.Stat{Server: server}
		var mem float64
		if err := rows.Scan(&x.T, &x.CPU, &x.Load, &mem, &x.MemTotal, &x.DiskUsed, &x.DiskTotal, &x.NetRx, &x.NetTx); err != nil {
			return nil, err
		}
		x.MemUsed = uint64(mem)
		out = append(out, x)
	}
	return out, rows.Err()
}

// ---------- alerts ----------

// How an alert was sent, and how that went.
const (
	viaBridge = "bridge"
	viaOwn    = "instance"

	statePending = "pending"
	stateSent    = "sent"
	stateFailed  = "failed"
)

type alertRow struct {
	Instance string    `json:"instance"` // ID; "" is Bridge itself
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Received time.Time `json:"-"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"`
	Title    string    `json:"title"`
	Message  string    `json:"message"`
	Link     string    `json:"link,omitempty"`
	Via      string    `json:"via"`
	State    string    `json:"state"`
	Channels []string  `json:"channels"`
	Error    string    `json:"error,omitempty"`
	Tries    int       `json:"-"`
	Next     time.Time `json:"-"`
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// putAlert adds an alert. One that is known already was taken before, and
// the answer got lost: only how the instance sent it may be news.
func putAlert(ctx context.Context, tx execer, a alertRow) error {
	ch, _ := json.Marshal(a.Channels)
	_, err := tx.ExecContext(ctx, `INSERT INTO alerts(instance,id,at,received,kind,severity,title,message,link,via,state,channels,error,next)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(instance,id) DO UPDATE SET channels=excluded.channels, state=excluded.state, via=excluded.via, error=''
		WHERE excluded.via='instance' AND excluded.state='sent' AND alerts.state<>'sent'`,
		a.Instance, a.ID, ms(a.At), ms(a.Received), a.Kind, a.Severity, a.Title, a.Message, a.Link, a.Via, a.State, string(ch), a.Error, ms(a.Next))
	return err
}

const alertCols = `instance,id,at,received,kind,severity,title,message,link,via,state,channels,error,tries,next`

func (s *Store) queryAlerts(ctx context.Context, where string, args ...any) ([]alertRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+alertCols+` FROM alerts `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []alertRow{}
	for rows.Next() {
		var a alertRow
		var t, rec, next int64
		var ch string
		if err := rows.Scan(&a.Instance, &a.ID, &t, &rec, &a.Kind, &a.Severity, &a.Title, &a.Message, &a.Link, &a.Via, &a.State, &ch, &a.Error, &a.Tries, &next); err != nil {
			return nil, err
		}
		a.At, a.Received, a.Next = at(t), at(rec), at(next)
		_ = json.Unmarshal([]byte(ch), &a.Channels)
		if a.Channels == nil {
			a.Channels = []string{}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// due are the alerts to send now, oldest first.
func (s *Store) due(ctx context.Context, now time.Time) ([]alertRow, error) {
	return s.queryAlerts(ctx, `WHERE state='pending' AND next<=? ORDER BY at LIMIT 50`, ms(now))
}

// putOwn adds an alert of Bridge's, in place of failed attempts at the same.
func (s *Store) putOwn(ctx context.Context, a alertRow) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM alerts WHERE instance=? AND title=? AND kind=? AND via='bridge' AND state='failed' AND at>?`,
		a.Instance, a.Title, a.Kind, ms(a.At.Add(-24*time.Hour))); err != nil {
		return err
	}
	return putAlert(ctx, s.db, a)
}

// attempted notes how sending an alert went.
func (s *Store) attempted(ctx context.Context, a alertRow) error {
	ch, _ := json.Marshal(a.Channels)
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET state=?, channels=?, error=?, tries=?, next=? WHERE instance=? AND id=? AND state='pending'`,
		a.State, string(ch), a.Error, a.Tries, ms(a.Next), a.Instance, a.ID)
	return err
}

// ---------- housekeeping ----------

const (
	keepStats  = 30 * 24 * time.Hour
	keepAlerts = 90 * 24 * time.Hour
)

// Backstops so no single instance can fill Bridge even within the age
// window: a ceiling of rows kept per instance, newest first. Both sit well
// above what an honest instance stores (stats are 5-minute averages, so one
// server fills ~8,640 rows a month). Vars so a test can lower them.
var (
	maxStatsPerInstance  int64 = 2_000_000
	maxAlertsPerInstance int64 = 10_000
)

func (s *Store) prune(ctx context.Context, now time.Time) error {
	for _, q := range []struct {
		sql string
		arg int64
	}{
		{`DELETE FROM stats WHERE t<?`, now.Add(-keepStats).Unix()},
		{`DELETE FROM alerts WHERE at<? AND state<>'pending'`, ms(now.Add(-keepAlerts))},
		{`DELETE FROM sessions WHERE expires<=?`, ms(now)},
		{`DELETE FROM joins WHERE expires<=?`, ms(now)},
		// Per-instance ceilings (newest kept). Pending alerts are left for
		// the delivery loop to resolve, never dropped here.
		{`DELETE FROM stats WHERE (instance,server,t) IN (
			SELECT instance,server,t FROM (
				SELECT instance,server,t, row_number() OVER (PARTITION BY instance ORDER BY t DESC) AS rn FROM stats
			) WHERE rn>?)`, maxStatsPerInstance},
		{`DELETE FROM alerts WHERE state<>'pending' AND (instance,id) IN (
			SELECT instance,id FROM (
				SELECT instance,id, row_number() OVER (PARTITION BY instance ORDER BY at DESC) AS rn FROM alerts WHERE state<>'pending'
			) WHERE rn>?)`, maxAlertsPerInstance},
	} {
		if _, err := s.db.ExecContext(ctx, q.sql, q.arg); err != nil {
			return err
		}
	}
	return nil
}

// ---------- sessions ----------

// Session is a signed-in browser.
type Session struct {
	ID        string    `json:"id"`
	TokenFP   string    `json:"-"`
	Who       string    `json:"who"`
	Method    string    `json:"method"`
	Role      string    `json:"role"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"userAgent"`
	CreatedAt time.Time `json:"createdAt"`
	LastSeen  time.Time `json:"lastSeen"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (s *Store) addSession(ctx context.Context, hash string, x Session) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(id,hash,token_fp,who,method,role,ip,user_agent,created,last_seen,expires) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		x.ID, hash, x.TokenFP, x.Who, x.Method, x.Role, x.IP, x.UserAgent, ms(x.CreatedAt), ms(x.LastSeen), ms(x.ExpiresAt))
	return err
}

func (s *Store) sessions(ctx context.Context, where string, args ...any) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,token_fp,who,method,role,ip,user_agent,created,last_seen,expires FROM sessions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var x Session
		var c, l, e int64
		if err := rows.Scan(&x.ID, &x.TokenFP, &x.Who, &x.Method, &x.Role, &x.IP, &x.UserAgent, &c, &l, &e); err != nil {
			return nil, err
		}
		x.CreatedAt, x.LastSeen, x.ExpiresAt = at(c), at(l), at(e)
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) touchSession(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen=? WHERE id=?`, ms(now), id)
	return err
}

func (s *Store) deleteSessions(ctx context.Context, where string, args ...any) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
