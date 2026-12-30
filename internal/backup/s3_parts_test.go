package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeVersion struct {
	id     int
	body   []byte
	marker bool
	at     time.Time
}

// versionedS3 is a bucket that keeps versions, as Backblaze B2 does, and
// takes uploads in parts.
type versionedS3 struct {
	mu       sync.Mutex
	files    map[string][]fakeVersion // newest last
	uploads  map[string]map[int][]byte
	next     int
	parts    int
	failPart int // so many parts are answered with 503
	noList   bool
	brokenUp bool // completing answers 200 with an error in it
	aborted  int
}

func (f *versionedS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key, q := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/b"), "/"), r.URL.Query()
	body, _ := io.ReadAll(r.Body)
	add := func(v fakeVersion) {
		f.next++
		v.id, v.at = f.next, time.Now()
		f.files[key] = append(f.files[key], v)
	}
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		f.next++
		id := fmt.Sprint("up", f.next)
		f.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
	case r.Method == "PUT" && q.Has("partNumber"):
		if f.failPart > 0 {
			f.failPart--
			w.WriteHeader(503)
			return
		}
		f.parts++
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"e%d"`, n))
	case r.Method == "POST" && q.Has("uploadId"):
		if f.brokenUp {
			io.WriteString(w, `<?xml version="1.0"?><Error><Code>InternalError</Code><Message>try again</Message></Error>`)
			return
		}
		var in struct {
			Parts []struct {
				PartNumber int
				ETag       string
			} `xml:"Part"`
		}
		_ = xml.Unmarshal(body, &in)
		var all []byte
		for i, p := range in.Parts {
			if p.PartNumber != i+1 || p.ETag != fmt.Sprintf(`"e%d"`, i+1) {
				w.WriteHeader(400)
				return
			}
			all = append(all, f.uploads[q.Get("uploadId")][p.PartNumber]...)
		}
		delete(f.uploads, q.Get("uploadId"))
		add(fakeVersion{body: all})
		io.WriteString(w, `<CompleteMultipartUploadResult></CompleteMultipartUploadResult>`)
	case r.Method == "DELETE" && q.Has("uploadId"):
		f.aborted++
		delete(f.uploads, q.Get("uploadId"))
		w.WriteHeader(204)
	case r.Method == "PUT":
		add(fakeVersion{body: body})
	case r.Method == "DELETE" && q.Has("versionId"):
		var left []fakeVersion
		for _, v := range f.files[key] {
			if fmt.Sprint(v.id) != q.Get("versionId") {
				left = append(left, v)
			}
		}
		f.files[key] = left
		if left == nil {
			delete(f.files, key)
		}
		w.WriteHeader(204)
	case r.Method == "DELETE":
		add(fakeVersion{marker: true})
		w.Header().Set("x-amz-delete-marker", "true")
		w.WriteHeader(204)
	case r.Method == "GET" && q.Has("versions"):
		if f.noList {
			w.WriteHeader(403)
			return
		}
		io.WriteString(w, `<ListVersionsResult>`)
		for k, vs := range f.files {
			if !strings.HasPrefix(k, q.Get("prefix")) {
				continue
			}
			for i, v := range vs {
				el := map[bool]string{true: "DeleteMarker", false: "Version"}[v.marker]
				fmt.Fprintf(w, `<%s><Key>%s</Key><VersionId>%d</VersionId><IsLatest>%v</IsLatest><LastModified>%s</LastModified><Size>%d</Size></%s>`,
					el, k, v.id, i == len(vs)-1, v.at.UTC().Format(time.RFC3339), len(v.body), el)
			}
		}
		io.WriteString(w, `</ListVersionsResult>`)
	case r.Method == "GET" && q.Has("uploads"):
		io.WriteString(w, `<ListMultipartUploadsResult><Upload><Key>p/apps/20260101-030000/a.pfyb</Key><UploadId>old</UploadId><Initiated>2026-01-01T03:00:00Z</Initiated></Upload>`+
			`<Upload><Key>p/other.zip</Key><UploadId>theirs</UploadId><Initiated>2026-01-01T03:00:00Z</Initiated></Upload></ListMultipartUploadsResult>`)
	default:
		if vs := f.files[key]; len(vs) > 0 && !vs[len(vs)-1].marker {
			_, _ = w.Write(vs[len(vs)-1].body)
			return
		}
		w.WriteHeader(404)
	}
}

func newVersioned(t *testing.T) (*versionedS3, *s3Client) {
	f := &versionedS3{files: map[string][]fakeVersion{}, uploads: map[string]map[int][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newS3(S3Config{Endpoint: srv.URL, Bucket: "b", Prefix: "p/", AccessKeyID: "key", SecretAccessKey: "s"})
	c.partSize, c.pause = 1000, time.Millisecond
	return f, c
}

func TestS3Parts(t *testing.T) {
	f, c := newVersioned(t)
	ctx := context.Background()
	want := bytes.Repeat([]byte("0123456"), 500) // 3500 bytes: four parts
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	f.failPart = 2
	if err := c.Put(ctx, "apps/20261210-030000/a.pfyb", path); err != nil {
		t.Fatal(err)
	}
	rc, err := c.Open(ctx, "apps/20261210-030000/a.pfyb")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, want) || f.parts != 4 {
		t.Fatalf("%d bytes in %d parts", len(got), f.parts)
	}
	f.failPart = 100
	if err := c.Put(ctx, "apps/20261210-030000/b.pfyb", path); errCode(err) != codeUnreachable {
		t.Fatal(err)
	}
	f.failPart, f.brokenUp = 0, true
	if err := c.Put(ctx, "apps/20261210-030000/b.pfyb", path); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Fatal(err)
	}
	if f.aborted != 2 || len(f.uploads) != 0 || len(f.files) != 1 {
		t.Fatalf("left behind: %d called off, %v", f.aborted, f.uploads)
	}
	for _, x := range []struct{ size, want int64 }{{5 << 30, 128 << 20}, {5 << 40, 583 << 20}} {
		if got := partSizeFor(x.size, 128<<20); got != x.want || x.size/got > 10000 {
			t.Errorf("part size for %d: %d", x.size, got)
		}
	}
}

func TestS3DeletesVersions(t *testing.T) {
	f, c := newVersioned(t)
	ctx := context.Background()
	path := localFile(t, 10)
	name, other := "apps/20261210-030000/a.pfyb", "apps/20261210-030000/a.pfyb2"
	for _, n := range []string{name, name, other} {
		if err := c.Put(ctx, n, path); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Delete(ctx, name); err != nil {
		t.Fatal(err)
	}
	if len(f.files["p/"+name]) != 0 || len(f.files["p/"+other]) != 1 {
		t.Fatalf("%v", f.files)
	}
	// A key that may not list versions still hides the file, and says so.
	f.noList = true
	if err := c.Put(ctx, name, path); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, name); err == nil || !strings.Contains(err.Error(), "still keeps") {
		t.Fatal(err)
	}
	if n, _, err := c.sweep(ctx, func(string, time.Time) bool { return true }); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	f.noList = false
	asked := ""
	n, size, err := c.sweep(ctx, func(name string, _ time.Time) bool { asked += name; return true })
	if n != 1 || size != 10 || err != nil || asked != name || len(f.files) != 1 {
		t.Fatalf("%d %d %v, asked %q, left %v", n, size, err, asked, f.files)
	}
	if f.aborted != 2 {
		t.Fatalf("%d uploads called off, want the old one of ours each time", f.aborted)
	}
}

// Only what every rule is done with goes for good.
func TestSweepRules(t *testing.T) {
	w := twoTargets(t, true)
	f, c := newVersioned(t)
	ctx := context.Background()
	l := Location{ID: w.cloudID, Name: "a"}
	now := time.Now().UTC()
	run := func(days int) string { return now.AddDate(0, 0, -days).Format(runIDFormat) }
	put := func(name string, hiddenDays int) {
		f.next += 2
		f.files["p/"+name] = []fakeVersion{{id: f.next - 1, body: []byte("x")}, {id: f.next, marker: true, at: now.AddDate(0, 0, -hiddenDays)}}
	}
	put("apps/"+run(400)+"/old.pfyb", 30)
	put("apps/"+run(400)+"/justhidden.pfyb", 1)
	put("apps/"+run(9)+"/early.pfyb", 8)
	put("apps/"+run(400)+"/notours.zip", 30)
	rule, err := w.m.rulesFor(ctx, w.cloudID)
	if err != nil {
		t.Fatal(err)
	}
	w.m.sweepTarget(ctx, c, l, []rules{rule}, nil, now)
	if len(f.files) != 3 || f.files["p/apps/"+run(400)+"/old.pfyb"] != nil {
		t.Fatalf("%v", f.files)
	}
	put("apps/"+run(401)+"/old.pfyb", 30)
	w.m.sweepTarget(ctx, c, l, []rules{rule}, nil, now.Add(time.Hour))
	if len(f.files) != 4 {
		t.Fatal("swept twice in a day")
	}
}
