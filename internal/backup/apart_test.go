package backup

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// A backup and a restore of one service take turns; the other services'
// backups don't wait.
func TestBackupWaitsForARestore(t *testing.T) {
	w := twoTargets(t, true)
	ctx := context.Background()
	if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.app, Enabled: true, Volumes: []string{"uploads"}}); err != nil {
		t.Fatal(err)
	}
	free, err := w.m.Hold(ctx, w.db) // as a restore does
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.m.Start(Apps, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	items := func() (out []string) {
		run := w.last(t)
		for _, it := range run.Items {
			out = append(out, it.Kind)
		}
		return out
	}
	eventually(t, "the other service's backup", func() bool { return slices.Equal(items(), []string{"volume"}) })
	time.Sleep(100 * time.Millisecond)
	if got := items(); len(got) != 1 {
		t.Fatalf("backed up during a restore: %v", got)
	}
	free()
	eventually(t, "the rest", func() bool { return w.last(t).State == "succeeded" })
	if got := w.last(t); got.ID != r.ID || len(got.Items) != 3 {
		t.Errorf("%+v", got)
	}

	// And a restore waits for the backup that reads the service.
	reading, goOn := make(chan struct{}), make(chan struct{})
	w.m.eng = slowDump{w.eng, reading, goOn}
	if _, err := w.m.Start(Apps, "test", []string{w.app}); err != nil {
		t.Fatal(err)
	}
	<-reading
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := w.m.Hold(short, w.app); err == nil {
		t.Error("a restore started while its service was backed up")
	}
	close(goOn)
	if free, err = w.m.Hold(ctx, w.app); err != nil {
		t.Fatal(err)
	}
	free()
	eventually(t, "the backup to end", func() bool { return !w.m.Busy() })
}

type slowDump struct {
	*fakeEngine
	reading, goOn chan struct{}
}

func (s slowDump) DumpVolume(ctx context.Context, id, vol string, w io.Writer) error {
	close(s.reading)
	<-s.goOn
	return s.fakeEngine.DumpVolume(ctx, id, vol, w)
}

func TestOnePlaceOneLocation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	s3 := func(endpoint, bucket, prefix string) Location {
		return Location{S3Config: S3Config{Endpoint: endpoint, Bucket: bucket, Prefix: prefix, Region: "r", AccessKeyID: "a", SecretAccessKey: "s"}}
	}
	sftp := func(host, user, path string) Location {
		return Location{Type: TypeSFTP, SFTP: &SFTPConfig{Host: host, User: user, Password: "p", Path: path}}
	}
	folder := func(path string) Location { return Location{Type: TypeFolder, Folder: &FolderConfig{Path: path}} }
	for i, c := range []struct {
		l  Location
		ok bool
	}{
		{s3("https://nas.example.com:9000", "b", "x"), true},
		{s3("https://NAS.example.com:9000/", "b", "/x/"), false},
		{s3("https://nas.example.com:9000", "b", "y"), true},
		{s3("https://nas.example.com:9000", "c", "x"), true},
		{s3("https://nas.example.com", "b", "x"), true},
		{s3("https://nas.example.com:443", "b", "x"), false},
		{sftp("nas.example.com", "me", "backups"), true},
		{sftp("NAS.example.com", "me", "backups/"), false},
		{sftp("nas.example.com", "you", "backups"), true},
		{sftp("nas.example.com", "me", "/srv/b"), true},
		{sftp("nas.example.com", "you", "/srv/b"), false},
		{folder("/mnt/nas"), true},
		{folder("/mnt/nas/"), false},
	} {
		c.l.Name = "place " + string(rune('a'+i))
		_, err := e.m.SaveLocation(ctx, c.l)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.l.where(), err)
		}
		if err != nil && !strings.Contains(err.Error(), "already keeps its copies in that place") {
			t.Errorf("%s: %v", c.l.where(), err)
		}
	}
	// One can still be renamed, but not moved onto another.
	ls, _ := e.m.Locations(ctx)
	l := ls[0]
	l.Name = "renamed"
	if _, err := e.m.SaveLocation(ctx, l); err != nil {
		t.Error(err)
	}
	l.Prefix = "y"
	if _, err := e.m.SaveLocation(ctx, l); err == nil {
		t.Error("moved onto another location")
	}
}

// Two locations in one place, saved by an older version: a copy goes when
// the rules of both are done with it.
func TestLocationsInOnePlaceKeepEachOthersCopies(t *testing.T) {
	for how, want := range map[string]int{"both used": 6, "both short": 3, "one unused": 6} {
		t.Run(how, func(t *testing.T) {
			w := twoTargets(t, true)
			ctx := context.Background()
			ls, err := w.m.Locations(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for i := range ls {
				id, name := ls[i].ID, ls[i].Name
				ls[i] = ls[0]
				ls[i].ID, ls[i].Name = id, name
			}
			if err := w.m.saveLocations(ctx, ls); err != nil {
				t.Fatal(err)
			}
			w.m.openTarget = func(Location) (target, error) { return w.nas, nil }
			set := func(ts ...Target) {
				t.Helper()
				if _, err := w.m.SetAppDestination(ctx, Destination{Local: true, KeepLocal: 2, Targets: ts}); err != nil {
					t.Fatal(err)
				}
			}
			long := 365
			if how == "both short" {
				long = 7
			}
			short := Target{Storage: w.cloudID, KeepDays: 7}
			set(Target{Storage: w.nasID, KeepDays: 365}, Target{Storage: w.cloudID, KeepDays: 365})
			if _, err := w.m.SetPolicy(ctx, Policy{ServiceID: w.db, Enabled: true, Databases: []string{"db"}}); err != nil {
				t.Fatal(err)
			}
			r, err := w.m.RunNow(ctx, Apps, "test", nil)
			if err != nil {
				t.Fatal(err)
			}
			it := r.Items[0]
			for d := 60; d < 65; d++ {
				at := time.Now().UTC().AddDate(0, 0, -d)
				id := at.Format(runIDFormat)
				w.nas.files["apps/"+id+"/"+it.Name] = w.nas.files["apps/"+r.ID+"/"+it.Name]
				w.m.saveRun(ctx, Run{ID: id, Kind: Apps, State: "succeeded", StartedAt: at, Items: []Item{it}})
			}
			if how == "one unused" {
				set(short)
			} else {
				set(Target{Storage: w.nasID, KeepDays: long}, short)
			}
			l, err := w.m.Location(ctx, w.cloudID)
			if err != nil {
				t.Fatal(err)
			}
			rule, err := w.m.rulesFor(ctx, l.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.m.pruneTarget(ctx, w.nas, l, rule); err != nil {
				t.Fatal(err)
			}
			if got := w.nas.names(); len(got) != want {
				t.Errorf("%d copies are left, want %d", len(got), want)
			}
			if want > 3 {
				return
			}
			runs, _ := w.m.Runs(ctx, Apps)
			for _, r := range runs {
				there := w.nas.files["apps/"+r.ID+"/"+it.Name] != nil
				if got := r.Items[0].Copies; there != (len(got) == 2) || !there && len(got) > 0 {
					t.Errorf("%s: there %v, listed %s", r.ID, there, copiesOf(r.Items[0]))
				}
			}
		})
	}
}
