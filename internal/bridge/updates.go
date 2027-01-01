package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"boatyard/internal/bridge/self"
	"boatyard/internal/changelog"
)

// tagPrefix is how Bridge's releases are told from Boatyard's.
const tagPrefix = "bridge-v"

var asset = "boatyard-bridge-linux-" + runtime.GOARCH

// UpdateInfo answers "is there a newer Bridge, and can it be installed?".
type UpdateInfo struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"` // the newest one, when it is worth moving to
	URL       string `json:"url,omitempty"`
	Published string `json:"publishedAt,omitempty"`
	// Versions are Latest and the ones it is ahead of, newest first.
	Versions []versionNotes `json:"versions,omitempty"`
	// DevBuild: Current isn't a release but a development or custom build.
	DevBuild  bool      `json:"devBuild,omitempty"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
	Error     string    `json:"error,omitempty"` // of the last check

	// Cannot says why Bridge can't update itself.
	Cannot string `json:"cannot,omitempty"`
	// Installing is the version that is being downloaded.
	Installing string `json:"installing,omitempty"`
	// Failed is the last update, if it didn't work.
	Failed *self.Failure `json:"failed,omitempty"`
}

type versionNotes struct {
	Version   string `json:"version"`
	Published string `json:"publishedAt,omitempty"`
	Notes     string `json:"notes"`
	url       string
}

// Updates finds newer releases of Bridge and installs them.
type Updates struct {
	self    *self.Self
	version string
	repo    string // owner/name
	api     string
	web     string
	raw     string // files of the repository
	restart func()
	b       *Bridge

	checking sync.Mutex // one check at a time
	mu       sync.Mutex
	info     UpdateInfo
	job      string        // version being installed
	failed   *self.Failure // while downloading, before anything was replaced
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// NewUpdates looks at the releases of repo. github is another place than
// github.com, for tests, which serves both its API and its downloads.
// restart ends this Bridge so that the next one starts.
func NewUpdates(b *Bridge, me *self.Self, version, repo, github string, restart func()) (*Updates, error) {
	if !repoRe.MatchString(repo) {
		return nil, fmt.Errorf("%q isn't a GitHub repository, write it as owner/name", repo)
	}
	u := &Updates{self: me, version: version, repo: repo, api: "https://api.github.com", web: "https://github.com", raw: "https://raw.githubusercontent.com", restart: restart, b: b}
	if github != "" {
		u.api, u.web, u.raw = github, github, github
	}
	u.info = UpdateInfo{Current: version, DevBuild: !changelog.Released(version)}
	return u, nil
}

// Run looks once a day. A build without a version number doesn't ask.
func (u *Updates) Run(ctx context.Context) {
	if _, ok := changelog.Number(u.version); !ok {
		return
	}
	for {
		wait := 24 * time.Hour
		if in := u.Check(ctx, 0); in.Error != "" {
			u.b.log.Warn("look for a newer Bridge", "err", in.Error)
			wait = time.Hour
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Check asks GitHub, unless it did within maxAge.
func (u *Updates) Check(ctx context.Context, maxAge time.Duration) UpdateInfo {
	u.checking.Lock()
	defer u.checking.Unlock()
	last := u.Info()
	if last.Error != "" {
		maxAge = min(maxAge, 10*time.Second) // GitHub may be back
	}
	if time.Since(last.CheckedAt) < maxAge {
		return last
	}
	in := UpdateInfo{Current: u.version, DevBuild: !changelog.Released(u.version), CheckedAt: time.Now().UTC()}
	found, err := u.newer(ctx)
	if no := (refused{}); errors.As(err, &no) {
		var err2 error
		if found, err2 = u.newerWithoutAPI(ctx); err2 == nil {
			err = nil
		} else {
			u.b.log.Warn("look for a newer Bridge without GitHub's API", "err", err2)
		}
	}
	if ctx.Err() != nil {
		return u.Info() // nobody waits for it any more
	}
	switch {
	case err != nil:
		in.Error = err.Error()
		// What was found before is still true.
		old := u.Info()
		in.Latest, in.URL, in.Published, in.Versions = old.Latest, old.URL, old.Published, old.Versions
	case len(found) > 0:
		in.Latest, in.URL, in.Published, in.Versions = found[0].Version, found[0].url, found[0].Published, found
	}
	u.mu.Lock()
	u.info = in
	u.mu.Unlock()
	return u.Info()
}

// Info is what is known now.
func (u *Updates) Info() UpdateInfo {
	u.mu.Lock()
	in := u.info
	in.Installing, in.Failed = u.job, u.failed
	u.mu.Unlock()
	if err := u.self.Can(); err != nil {
		in.Cannot = err.Error()
	}
	if in.Failed == nil {
		in.Failed = u.self.Failed()
	}
	return in
}

// newer lists the releases worth moving to, newest first. A tag counts once
// its release has the binary for this machine.
func (u *Updates) newer(ctx context.Context) ([]versionNotes, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var refs []struct {
		Ref string `json:"ref"`
	}
	if _, err := u.ask(ctx, "/git/matching-refs/tags/"+tagPrefix, &refs); err != nil {
		return nil, err
	}
	var tags []string
	for _, r := range refs {
		tags = append(tags, strings.TrimPrefix(r.Ref, "refs/tags/"+tagPrefix))
	}
	var out []versionNotes
	for _, v := range u.offered(tags) { // GitHub answers 60 questions an hour
		var rel struct {
			URL        string `json:"html_url"`
			Published  string `json:"published_at"`
			Body       string `json:"body"`
			Prerelease bool   `json:"prerelease"`
			Assets     []struct {
				Name string `json:"name"`
			} `json:"assets"`
		}
		ok, err := u.ask(ctx, "/releases/tags/"+tagPrefix+v, &rel)
		if err != nil {
			return nil, err
		}
		has := func(name string) bool {
			for _, a := range rel.Assets {
				if a.Name == name {
					return true
				}
			}
			return false
		}
		if ok && !rel.Prerelease && has(asset) && has(asset+".sha256") {
			out = append(out, versionNotes{Version: v, Published: rel.Published, Notes: strings.TrimSpace(rel.Body), url: rel.URL})
		}
	}
	return out, nil
}

// offered picks the versions worth moving to, newest first, 15 at most.
func (u *Updates) offered(tags []string) []string {
	var versions []string
	for _, v := range tags {
		if changelog.Offer(v, u.version) && !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	slices.SortFunc(versions, func(a, b string) int {
		switch {
		case changelog.Newer(a, b):
			return -1
		case changelog.Newer(b, a):
			return 1
		}
		return 0
	})
	return versions[:min(len(versions), 15)]
}

// newerWithoutAPI is newer for when GitHub's API refuses. The API counts
// questions by address, so a machine that shares its address with others can
// be refused all the time. What Git and the downloads use isn't counted: the
// repository's tags, the release's files, and the notes in the changelog.
func (u *Updates) newerWithoutAPI(ctx context.Context) ([]versionNotes, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	refs, err := read(ctx, u.web+"/"+u.repo+".git/info/refs?service=git-upload-pack")
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, m := range tagRe.FindAllStringSubmatch(refs, -1) {
		tags = append(tags, m[1])
	}
	var out []versionNotes
	for _, v := range u.offered(tags) {
		_, err := read(ctx, u.web+"/"+u.repo+"/releases/download/"+tagPrefix+v+"/"+asset+".sha256")
		if no := (refused{}); errors.As(err, &no) && no.status == 404 {
			continue // a tag without a release, or not for this machine
		}
		if err != nil {
			return nil, err
		}
		out = append(out, versionNotes{Version: v, url: u.web + "/" + u.repo + "/releases/tag/" + tagPrefix + v})
	}
	if len(out) == 0 {
		return nil, nil
	}
	md, err := read(ctx, u.raw+"/"+u.repo+"/"+tagPrefix+out[0].Version+"/cmd/boatyard-bridge/CHANGELOG.md")
	if err != nil {
		u.b.log.Warn("read what the newer Bridge changes", "err", err) // the update works without
	}
	for _, c := range changelog.Parse(md) {
		for i := range out {
			if out[i].Version == c.Version {
				out[i].Notes, out[i].Published = c.Notes, c.Date
			}
		}
	}
	return out, nil
}

var tagRe = regexp.MustCompile(`refs/tags/` + tagPrefix + `(\d+\.\d+\.\d+)\n`)

// read returns a small file, or refused.
func read(ctx context.Context, url string) (string, error) {
	res, err := get(ctx, url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", refused{status: res.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	return string(raw), err
}

// refused is an answer of GitHub's that isn't one.
type refused struct {
	status int
	until  time.Time // when it answers this address again, if it said so
}

func (r refused) Error() string {
	if r.status != 403 && r.status != 429 {
		return fmt.Sprintf("GitHub answered HTTP %d", r.status)
	}
	when := "Try again later"
	if !r.until.IsZero() {
		when = "Try again after " + r.until.UTC().Format("15:04") + " UTC"
	}
	return fmt.Sprintf("GitHub takes no more questions from this server's address for now (HTTP %d). It counts them together with everyone who shares the address. %s", r.status, when)
}

// ask reads one answer of GitHub's API into v; false when there is none.
func (u *Updates) ask(ctx context.Context, path string, v any) (bool, error) {
	res, err := get(ctx, u.api+"/repos/"+u.repo+path)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return false, nil
	}
	if res.StatusCode != 200 {
		no := refused{status: res.StatusCode}
		if n, err := strconv.ParseInt(res.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && res.Header.Get("X-RateLimit-Remaining") == "0" {
			no.until = time.Unix(n, 0).Add(time.Minute)
		}
		return false, no
	}
	return true, json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(v)
}

func get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "boatyard-bridge")
	return http.DefaultClient.Do(req)
}

// Install downloads version and restarts into it. It returns at once; Info
// tells how the download goes.
func (u *Updates) Install(version string) error {
	in := u.Info()
	if in.Cannot != "" {
		return errf(409, "cannot_update", "run the install command on its server instead", "Bridge can't update itself: %s", in.Cannot)
	}
	if version == "" || version != in.Latest {
		return errf(409, "not_offered", "look for updates again", "%q isn't the version on offer", version)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.job != "" {
		return errf(409, "updating", "", "Bridge %s is being installed already", u.job)
	}
	u.job, u.failed = version, nil
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		u.b.log.Info("downloading an update", "version", version)
		if err := u.fetch(ctx, version); err != nil {
			u.b.log.Error("the update failed; nothing was changed", "version", version, "err", err)
			u.mu.Lock()
			u.job, u.failed = "", &self.Failure{Version: version, At: time.Now().UTC(), Error: err.Error()}
			u.mu.Unlock()
			return
		}
		u.restart()
	}()
	return nil
}

func (u *Updates) fetch(ctx context.Context, version string) error {
	url := u.web + "/" + u.repo + "/releases/download/" + tagPrefix + version + "/" + asset
	open := func(url string) (io.ReadCloser, error) {
		res, err := get(ctx, url)
		if err != nil {
			return nil, err
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			return nil, fmt.Errorf("the download answered HTTP %d", res.StatusCode)
		}
		return res.Body, nil
	}
	r, err := open(url + ".sha256")
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(r, 4096))
	r.Close()
	if err != nil {
		return err
	}
	sum, _, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
	if len(sum) != 64 {
		return errors.New("the release has no proper checksum")
	}
	if r, err = open(url); err != nil {
		return err
	}
	defer r.Close()
	return u.self.Put(ctx, version, r, sum)
}

// ---------- the panel's calls ----------

func (s *Server) system(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, 200, map[string]any{"version": s.version, "startedAt": s.started})
	return nil
}

func (s *Server) getUpdate(w http.ResponseWriter, r *http.Request) error {
	if s.updates == nil {
		return errf(404, "not_found", "", "this Bridge doesn't look for updates")
	}
	switch r.URL.Query().Get("check") {
	case "now":
		writeJSON(w, 200, s.updates.Check(r.Context(), 10*time.Second))
	case "no":
		writeJSON(w, 200, s.updates.Info())
	default:
		writeJSON(w, 200, s.updates.Check(r.Context(), 10*time.Minute))
	}
	return nil
}

func (s *Server) postUpdate(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Version string `json:"version"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if s.updates == nil {
		return errf(404, "not_found", "", "this Bridge doesn't look for updates")
	}
	if err := s.updates.Install(req.Version); err != nil {
		return err
	}
	writeJSON(w, 202, s.updates.Info())
	return nil
}
