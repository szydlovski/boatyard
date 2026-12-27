package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// bench is an intake with every rule on, and the alerts it sent.
type bench struct {
	t   *testing.T
	in  *Intake
	st  *memStore
	got []Alert
	now time.Time
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, st: &memStore{}, now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	b.in = &Intake{Store: b.st,
		Rules: func(context.Context) Rules {
			return Rules{DiskFreePercent: 10, CPUPercent: 90, MemoryPercent: 90, Restarts: true}
		},
		Alert:      func(_ context.Context, a Alert) { b.got = append(b.got, a) },
		Services:   func(context.Context) map[string]string { return map[string]string{"svc_1": "acme.prod.api"} },
		ServerName: func(_ context.Context, id string) string { return map[string]string{"srv_2": "node2"}[id] },
	}
	return b
}

func (b *bench) row(res int, s Sample) Row {
	b.now = b.now.Add(time.Duration(res) * time.Second)
	d, _ := json.Marshal(s)
	return Row{Res: res, At: b.now, Data: d}
}

// take reports rows for a server and returns the alerts' kinds and titles.
func (b *bench) take(server string, rows ...Row) string {
	b.t.Helper()
	if err := b.in.Take(context.Background(), server, rows); err != nil {
		b.t.Fatal(err)
	}
	return b.alerts()
}

func (b *bench) alerts() string {
	var out []string
	for _, a := range b.got {
		out = append(out, a.Kind+": "+a.Title)
	}
	b.got = nil
	return strings.Join(out, "; ")
}

func (b *bench) want(got, want string) {
	b.t.Helper()
	if got != want {
		b.t.Errorf("alerts %q, want %q", got, want)
	}
}

func disk(free uint64) map[string]Disk { return map[string]Disk{"/": {Used: 1000 - free, Total: 1000}} }

func TestIntakeChecksEveryServerOnItsOwn(t *testing.T) {
	b := newBench(t)
	// The main server's alerts name no server, another's do.
	b.want(b.take(Local, b.row(resAvg, Sample{CPU: 95, Disks: disk(500)})), "cpu_high: CPU at 95%")
	b.want(b.take("srv_2", b.row(resAvg, Sample{CPU: 97, Disks: disk(80)})), "disk_low: Disk almost full on node2: 8% free; cpu_high: CPU at 97% on node2")
	// Once each, until it is clearly over.
	b.want(b.take("srv_2", b.row(resAvg, Sample{CPU: 85, Disks: disk(120)})), "")
	b.want(b.take("srv_2", b.row(resAvg, Sample{CPU: 20, Disks: disk(200)})), "disk_ok: Disk space recovered on node2: 20% free; cpu_ok: CPU back down to 20% on node2")
	b.want(b.take(Local, b.row(resAvg, Sample{CPU: 96, Disks: disk(500)})), "")
	b.want(b.take(Local, b.row(resAvg, Sample{CPU: 5, MemUsed: 95, MemTotal: 100, Disks: disk(50)})),
		"disk_low: Disk almost full: 5% free; cpu_ok: CPU back down to 5%; memory_high: Memory at 95%")
	// A server that is removed starts afresh.
	b.take("srv_2", b.row(resAvg, Sample{CPU: 97}))
	b.in.Forget("srv_2")
	b.want(b.take("srv_2", b.row(resAvg, Sample{CPU: 97})), "cpu_high: CPU at 97% on node2")
}

func TestIntakeRestarts(t *testing.T) {
	b := newBench(t)
	again := Sample{Restarting: []string{"svc_1", "svc_gone"}}
	b.in.Take(context.Background(), "srv_2", []Row{b.row(resRaw, again)})
	if len(b.got) != 1 || b.got[0].Server != "srv_2" || !strings.Contains(b.got[0].Message, "Its container on node2 exits") {
		t.Fatalf("%+v", b.got)
	}
	b.want(b.alerts(), "container_restarting: acme.prod.api keeps restarting") // and not the unknown one
	b.want(b.take("srv_2", b.row(resRaw, again)), "")
	// An agent that didn't look says nothing about it; one that did, does.
	b.want(b.take("srv_2", b.row(resRaw, Sample{})), "")
	b.want(b.take("srv_2", b.row(resRaw, again)), "")
	b.want(b.take("srv_2", b.row(resRaw, Sample{Restarting: []string{}})), "")
	b.want(b.take("srv_2", b.row(resRaw, again)), "container_restarting: acme.prod.api keeps restarting")
}

// What a server couldn't report for a while fills in its history. Only its
// last word raises alerts.
func TestIntakeBacklog(t *testing.T) {
	b := newBench(t)
	b.want(b.take("srv_2", b.row(resAvg, Sample{CPU: 99}), b.row(resRaw, Sample{Restarting: []string{"svc_1"}}),
		b.row(resAvg, Sample{CPU: 10}), b.row(resRaw, Sample{Restarting: []string{}})), "")
	if n := len(b.st.rows[resAvg]) + len(b.st.rows[resRaw]); n != 4 {
		t.Errorf("%d samples stored, want 4", n)
	}
}

type fullStore struct{ *memStore }

func (fullStore) SaveMetric(context.Context, string, int, time.Time, []byte) error {
	return errors.New("disk is full")
}

// A disk so full that the sample can't be stored is reported all the same.
func TestIntakeAlertsWhenItCantStore(t *testing.T) {
	b := newBench(t)
	b.in.Store = fullStore{b.st}
	if err := b.in.Take(context.Background(), Local, []Row{b.row(resAvg, Sample{Disks: disk(0)})}); err == nil {
		t.Error("the failure went unnoticed")
	}
	b.want(b.alerts(), "disk_low: Disk almost full: 0% free")
}

// Nobody looked and none restart are told apart on the wire.
func TestRestartingOnTheWire(t *testing.T) {
	for want, s := range map[string]Sample{`"restarting":[]`: {Restarting: []string{}}, `"restarting":["a"]`: {Restarting: []string{"a"}}} {
		if d, _ := json.Marshal(s); !strings.Contains(string(d), want) {
			t.Errorf("%s, want %s", d, want)
		}
	}
	if d, _ := json.Marshal(Sample{}); strings.Contains(string(d), "restarting") {
		t.Errorf("%s", d)
	}
}

func TestSameDisk(t *testing.T) {
	ds := map[string]Disk{"/": {Used: 50 << 30, Total: 80 << 30}}
	if !sameDisk(ds, Disk{Used: 50<<30 + 4096, Total: 80 << 30}) || sameDisk(ds, Disk{Used: 40 << 30, Total: 80 << 30}) || sameDisk(ds, Disk{Used: 50 << 30, Total: 81 << 30}) {
		t.Error("told the wrong disks apart")
	}
}

func TestSize(t *testing.T) {
	for b, want := range map[uint64]string{512: "512 B", 12 << 20: "12.0 MiB", 3 << 40: "3.0 TiB"} {
		if got := Size(b); got != want {
			t.Errorf("%d: %s, want %s", b, got, want)
		}
	}
}
