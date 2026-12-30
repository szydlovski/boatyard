//go:build !windows

package oldname

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"boatyard/internal/secret"
)

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://a:b@passify-postgres:5432/x?h=passify-postgres": "postgres://a:b@boatyard-postgres:5432/x?h=boatyard-postgres",
		"passify-storage,passify-storage":                           "boatyard-storage,boatyard-storage",
		"http://passify-caddy:80":                                   "http://boatyard-caddy:80",
		"/opt/passify/data/files/a:/b":                              "/opt/boatyard/data/files/a:/b",
		"passify/shop-production-web:abc-r2":                        "boatyard/shop-production-web:abc-r2",
		"127.0.0.1:5000/passify/shop-production-web:abc-r2":         "127.0.0.1:5000/boatyard/shop-production-web:abc-r2",
		`root_domain = ".s3.passify.internal"`:                      `root_domain = ".s3.boatyard.internal"`,
		"dev.passify.service":                                       "dev.boatyard.service",
		// Names people gave.
		"passify.example.com":          "passify.example.com",
		"passify-prod-backups":         "passify-prod-backups",
		"tag:passify":                  "tag:passify",
		"passify-dev":                  "passify-dev",
		"passify-storage-of-mine":      "passify-storage-of-mine",
		"my-passify-storage":           "my-passify-storage",
		"ghcr.io/someone/passify/x:1":  "ghcr.io/someone/passify/x:1",
		"/opt/passify-other/data":      "/opt/passify-other/data",
		"https://example.com/passify/": "https://example.com/passify/",
	} {
		if got := Text(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestJSON(t *testing.T) {
	got, err := JSON([]byte(`{"n":12345678901234567890,"passify/a:1":["dev.passify.name",1.50],"x":"passify"}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"boatyard/a:1":["dev.boatyard.name",1.50],"n":12345678901234567890,"x":"passify"}`; string(got) != want {
		t.Errorf("%s, want %s", got, want)
	}
}

func TestEnvFile(t *testing.T) {
	got := EnvFile("# Passify settings. Restart after changing: systemctl restart passify\nPASSIFY_DATA=/opt/passify/data\nBOATYARD_LISTEN=127.0.0.1:7171\n#PASSIFY_ACME_EMAIL=\nHTTPS_PROXY=http://passify.example.com\n")
	want := "# Boatyard settings. Restart after changing: systemctl restart boatyard\nBOATYARD_DATA=/opt/boatyard/data\nBOATYARD_LISTEN=127.0.0.1:7171\n#BOATYARD_ACME_EMAIL=\nHTTPS_PROXY=http://passify.example.com\n"
	if got != want {
		t.Errorf("got %s", got)
	}
}

func TestUnit(t *testing.T) {
	if got := Unit("ExecStart=/opt/passify/passifyd\nOnFailure=passify-rollback.service\n"); strings.Contains(got, "assify") || !strings.Contains(got, "/opt/boatyard/boatyard-server") {
		t.Error(got)
	}
}

func TestMoveDatabase(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := open(filepath.Join(dir, "passify.db"), "&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE services(id TEXT PRIMARY KEY, live_image TEXT)`, `CREATE TABLE service_specs(service_id TEXT, revision INT, image TEXT, sealed TEXT, PRIMARY KEY(service_id, revision))`,
		`CREATE TABLE operations(id TEXT PRIMARY KEY, image TEXT)`, `CREATE TABLE env_vars(env_id TEXT, sealed TEXT)`, `CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE metrics(ts INT, data TEXT)`, `INSERT INTO metrics VALUES(1, '{"disks":{"/":{},"/opt/passify/data":{"used":1}}}')`,
		`INSERT INTO services VALUES('svc_1', 'passify/a-b-c:1')`, `INSERT INTO operations VALUES('op_1', 'postgres:17')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = db.Exec(`INSERT INTO service_specs VALUES('svc_1', 1, 'passify/a-b-c:1', ?)`, box.Seal([]byte(`{"env":{"DB":"postgres://passify-postgres/x"}}`)))
	_, _ = db.Exec(`INSERT INTO settings VALUES('panel.appearance', ?), ('plain', ?)`, box.Seal([]byte(`{"name":"Passify","theme":"graphite"}`)), box.Seal([]byte("a token, not JSON")))
	token := []byte("pfy_x\n")
	_ = os.WriteFile(filepath.Join(dir, "api-token"), token, 0o600)
	_, _ = db.Exec(`CREATE TABLE sessions(token_fp TEXT)`)
	_, _ = db.Exec(`CREATE TABLE oauth_grants(id TEXT, token_fp TEXT)`)
	_, _ = db.Exec(`INSERT INTO sessions VALUES(?)`, TokenPrint(token, "passify"))
	_, _ = db.Exec(`INSERT INTO oauth_grants VALUES('good', ?), ('ended', 'x')`, TokenPrint(token, "passify"))
	to := filepath.Join(dir, "boatyard.db")
	if err := moveDatabase(ctx, filepath.Join(dir, "passify.db"), to, filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	now, err := open(to, "")
	if err != nil {
		t.Fatal(err)
	}
	defer now.Close()
	for q, want := range map[string]string{
		`SELECT live_image FROM services`:                         "boatyard/a-b-c:1",
		`SELECT data FROM metrics`:                                `{"disks":{"/":{},"/opt/boatyard/data":{"used":1}}}`,
		`SELECT token_fp FROM sessions`:                           TokenPrint(token, "boatyard"),
		`SELECT token_fp FROM oauth_grants WHERE id='good'`:       TokenPrint(token, "boatyard"),
		`SELECT token_fp FROM oauth_grants WHERE id='ended'`:      "x",
		`SELECT image FROM operations`:                            "postgres:17",
		`SELECT image FROM service_specs`:                         "boatyard/a-b-c:1",
		`SELECT sealed FROM service_specs`:                        `{"env":{"DB":"postgres://boatyard-postgres/x"}}`,
		`SELECT value FROM settings WHERE key='panel.appearance'`: `{"name":"Boatyard","theme":"graphite"}`,
		`SELECT value FROM settings WHERE key='plain'`:            "a token, not JSON",
		`SELECT value FROM settings WHERE key='` + DNSKey + `'`:   "true",
	} {
		var got string
		if err := now.QueryRow(q).Scan(&got); err != nil {
			t.Fatal(q, err)
		}
		if b, err := box.Unseal(got); err == nil {
			got = string(b)
		}
		if got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	var was string
	if _ = db.QueryRow(`SELECT live_image FROM services`).Scan(&was); was != "passify/a-b-c:1" {
		t.Error("the old database changed")
	}
}
