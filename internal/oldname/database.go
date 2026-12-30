//go:build !windows

package oldname

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	_ "modernc.org/sqlite"

	"boatyard/internal/secret"
)

// DNSKey is the setting that says that the records and the tunnel at the DNS
// provider still carry the old name.
const DNSKey = "dns.oldName"

func own(p string, st os.FileInfo) error {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return os.Lchown(p, int(s.Uid), int(s.Gid))
	}
	return nil
}

func open(path, more string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)"+more)
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func countServers(ctx context.Context, path string) (n int, err error) {
	db, err := open(path, "")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return n, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers`).Scan(&n)
}

// moveDatabase writes a copy of the database with the new names. The old one
// stays as it is.
func moveDatabase(ctx context.Context, from, to, key string) error {
	box, err := secret.Open(key)
	if err != nil {
		return err
	}
	old, err := open(from, "")
	if err != nil {
		return err
	}
	defer old.Close()
	if _, err := old.ExecContext(ctx, `VACUUM INTO ?`, to); err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if err := os.Chmod(to, 0o600); err != nil {
		return err
	}
	db, err := open(to, "&_pragma=synchronous(FULL)")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, c := range []struct{ table, column string }{{"services", "live_image"}, {"service_specs", "image"}, {"operations", "image"}} {
		if err := each(ctx, tx, c.table, c.column, func(v string) (string, error) { return Image(v), nil }); err != nil {
			return err
		}
	}
	// Specs, variables and settings are sealed JSON; some settings are not JSON.
	sealed := func(v string) (string, error) {
		b, err := box.Unseal(v)
		if err != nil {
			return "", err
		}
		n, err := JSON(b)
		if err != nil {
			n = []byte(Text(string(b)))
		}
		if string(n) == string(b) {
			return v, nil
		}
		return box.Seal(n), nil
	}
	for _, c := range []struct{ table, column string }{{"service_specs", "sealed"}, {"env_vars", "sealed"}, {"settings", "value"}} {
		if err := each(ctx, tx, c.table, c.column, sealed); err != nil {
			return err
		}
	}
	// What was named Passify because nobody gave it a name, and the
	// repository updates come from.
	for key, words := range map[string][2]string{
		"panel.appearance":   {`"name":"Passify"`, `"name":"Boatyard"`},
		"system.releaseRepo": {`szydlovski/passify"`, `szydlovski/boatyard"`},
	} {
		var v string
		err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		b, err := box.Unseal(v)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value=? WHERE key=?`, box.Seal([]byte(strings.Replace(string(b), words[0], words[1], 1))), key); err != nil {
			return err
		}
	}
	// Sign-ins are tied to the API token by a print of it that has the name
	// in it; without this every connected assistant is signed out.
	if t, err := os.ReadFile(filepath.Join(filepath.Dir(key), "api-token")); err == nil {
		was, now := TokenPrint(t, "passify"), TokenPrint(t, "boatyard")
		for _, table := range []string{"sessions", "oauth_grants"} {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET token_fp=? WHERE token_fp=?`, now, was); err != nil {
				return err
			}
		}
	}
	// The disk charts go by folder.
	if _, err := tx.ExecContext(ctx, `UPDATE metrics SET data=replace(data, '"/opt/passify', '"/opt/boatyard') WHERE instr(data, '"/opt/passify') > 0`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings(key, value) VALUES(?, ?)`, DNSKey, box.Seal([]byte("true"))); err != nil {
		return err
	}
	return tx.Commit()
}

// TokenPrint is what api.Server.tokenFP makes of the API token, under a name.
func TokenPrint(token []byte, name string) string {
	m := hmac.New(sha256.New, bytes.TrimSpace(token))
	m.Write([]byte(name + " session fingerprint"))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

func each(ctx context.Context, tx *sql.Tx, table, column string, fn func(string) (string, error)) error {
	rows, err := tx.QueryContext(ctx, `SELECT rowid, `+column+` FROM `+table)
	if err != nil {
		return err
	}
	change := map[int64]string{}
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			rows.Close()
			return err
		}
		n, err := fn(v)
		if err != nil {
			rows.Close()
			return fmt.Errorf("%s %d: %w", table, id, err)
		}
		if n != v {
			change[id] = n
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, v := range change {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET `+column+`=? WHERE rowid=?`, v, id); err != nil {
			return err
		}
	}
	return nil
}

// Restored is a file that a restored backup has when it is from before the
// new name.
const Restored = "before-boatyard.restored"

// MoveRestored puts the new names in the data of such a backup.
func MoveRestored(ctx context.Context, data string) error {
	if !exists(filepath.Join(data, Restored)) {
		return nil
	}
	from, to := filepath.Join(data, "passify.db"), filepath.Join(data, "boatyard.db")
	if err := os.Rename(to, from); err != nil {
		return err
	}
	if err := moveDatabase(ctx, from, to, filepath.Join(data, "master.key")); err != nil {
		return err
	}
	if err := newFiles(data); err != nil {
		return err
	}
	for _, p := range []string{from, from + "-wal", from + "-shm", kept(data), filepath.Join(data, Restored)} {
		if err := gone(p); err != nil {
			return err
		}
	}
	return nil
}
