package bridge

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"boatyard/internal/report"
	"boatyard/internal/secret"
)

func capTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(filepath.Join(dir, "bridge.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func (s *Store) rawInstance(t *testing.T, id string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO instances(id,name,token_hash,joined,last_seen) VALUES(?,?,?,?,?)`,
		id, id, "h-"+id, int64(0), int64(0)); err != nil {
		t.Fatal(err)
	}
}

func (s *Store) countStats(t *testing.T, id string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM stats WHERE instance=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSaveReportDropsForgedServers: stats for servers the instance does not
// report are refused, so a flood of made-up server names cannot pile up.
func TestSaveReportDropsForgedServers(t *testing.T) {
	st := capTestStore(t)
	ctx := context.Background()
	st.rawInstance(t, "inst1")
	now := time.Now()
	r := &report.Report{Servers: []report.Server{{ID: "s1"}, {ID: "s2"}}}
	var stats []report.Stat
	stats = append(stats, report.Stat{Server: "s1", T: now.Unix()})
	stats = append(stats, report.Stat{Server: report.Main, T: now.Unix()})
	for i := 0; i < 100; i++ {
		stats = append(stats, report.Stat{Server: "forged-" + time.Duration(i).String(), T: now.Unix() + int64(i)})
	}
	if err := st.saveReport(ctx, "inst1", now, r, nil, stats); err != nil {
		t.Fatal(err)
	}
	if n := st.countStats(t, "inst1"); n != 2 { // s1 and local only
		t.Fatalf("kept %d stat rows, want 2 (only reported servers)", n)
	}
}

// TestPrunePerInstanceCeiling: beyond the per-instance ceiling, only the
// newest rows survive, and one instance's flood does not touch another's.
func TestPrunePerInstanceCeiling(t *testing.T) {
	st := capTestStore(t)
	ctx := context.Background()
	st.rawInstance(t, "flood")
	st.rawInstance(t, "quiet")

	old, oldA := maxStatsPerInstance, maxAlertsPerInstance
	maxStatsPerInstance, maxAlertsPerInstance = 5, 3
	t.Cleanup(func() { maxStatsPerInstance, maxAlertsPerInstance = old, oldA })

	base := time.Now().Unix()
	ins := func(inst string, n int) {
		for i := 0; i < n; i++ {
			if _, err := st.db.Exec(`INSERT INTO stats(instance,server,t,cpu,load,mem_used,mem_total,disk_used,disk_total,net_rx,net_tx) VALUES(?,?,?,0,0,0,0,0,0,0,0)`,
				inst, "s1", base+int64(i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	ins("flood", 50)
	ins("quiet", 2)

	// Alerts: 6 sent + 1 pending for flood; pending must never be dropped.
	nowMs := ms(time.Now())
	for i := 0; i < 6; i++ {
		if _, err := st.db.Exec(`INSERT INTO alerts(instance,id,at,received,kind,severity,title,message,link,via,state) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			"flood", "a"+time.Duration(i).String(), nowMs+int64(i), nowMs+int64(i), "k", "info", "t", "m", "", viaOwn, stateSent); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.Exec(`INSERT INTO alerts(instance,id,at,received,kind,severity,title,message,link,via,state,next) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		"flood", "pending1", nowMs+99, nowMs+99, "k", "info", "t", "m", "", viaBridge, statePending, nowMs+99); err != nil {
		t.Fatal(err)
	}

	if err := st.prune(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	if n := st.countStats(t, "flood"); n != 5 {
		t.Errorf("flood stats kept %d, want 5", n)
	}
	if n := st.countStats(t, "quiet"); n != 2 {
		t.Errorf("quiet instance lost rows to another's flood: kept %d, want 2", n)
	}
	var newest int64
	if err := st.db.QueryRow(`SELECT min(t) FROM stats WHERE instance='flood'`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if want := base + 45; newest != want { // kept the 5 newest of 50
		t.Errorf("kept the wrong rows: min t %d, want %d", newest, want)
	}
	var sent, pending int
	st.db.QueryRow(`SELECT count(*) FROM alerts WHERE instance='flood' AND state='sent'`).Scan(&sent)
	st.db.QueryRow(`SELECT count(*) FROM alerts WHERE instance='flood' AND state='pending'`).Scan(&pending)
	if sent != 3 {
		t.Errorf("sent alerts kept %d, want 3", sent)
	}
	if pending != 1 {
		t.Errorf("a pending alert was dropped by the ceiling: kept %d, want 1", pending)
	}
}
