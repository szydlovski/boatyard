package stack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"boatyard/internal/spec"
)

// AppsFile is what boatyard apply reads: several apps of one server, each a
// named group of services in a project. Everything it doesn't name is left
// alone. Unlike a boatyard.json it belongs to nobody's code: it says which
// repository or image each service comes from.
type AppsFile struct {
	Schema string `json:"$schema,omitempty"`
	// ID names the file on the server for good: which services are its own
	// is kept under it, wherever the file is moved.
	ID string `json:"id"`
	// Panel is the host name of the panel of the one server it is for.
	Panel       string `json:"panel"`
	Description string `json:"description,omitempty"`
	// Apps by ID, which like the file's own stays the same for good.
	Apps map[string]App `json:"apps"`
}

// App is a named group of services in one environment of a project.
type App struct {
	Project     string                     `json:"project"`
	Environment string                     `json:"environment,omitempty"` // default production
	Description string                     `json:"description,omitempty"`
	Inputs      map[string]Input           `json:"inputs,omitempty"`
	Services    map[string]json.RawMessage `json:"services"`
}

// AppService is one service of an apps file.
type AppService struct {
	App, Project, Environment, Name string
	Kind                            spec.Kind
	// Raw is everything the file says about it, Spec only what goes into
	// its spec.
	Raw, Spec json.RawMessage
	Extra
}

// Extra is what an apps file says about a service besides its spec.
type Extra struct {
	// Backups: {"hour": 3} for everything it has every day at that hour,
	// false for none needed. Left out, the file has no say in it.
	Backups *AppBackups `json:"backups,omitempty"`
	// ImageTag "deploy": deploys choose the image's tag. The one in the
	// file is only where a new service starts.
	ImageTag string `json:"imageTag,omitempty"`
	// Source "upload": its code is a folder sent from a computer or CI.
	Source string `json:"source,omitempty"`
	// RenamedFrom is what the service was called before. "" says that it is
	// new, where Boatyard can't tell.
	RenamedFrom *string `json:"renamedFrom,omitempty"`
}

// extraKeys are the keys of Extra.
var extraKeys = []string{"backups", "imageTag", "source", "renamedFrom"}

const (
	TagFromDeploys = "deploy"
	SourceUpload   = "upload"
	uploadWaiting  = uploadPrefix + "waiting" // engine.UploadWaiting
)

// DeploysPickTag: deploys choose the image's tag, not the file.
func (e Extra) DeploysPickTag() bool { return e.ImageTag == TagFromDeploys }

// Uploaded: its code is sent as a folder.
func (e Extra) Uploaded() bool { return e.Source == SourceUpload }

// AppBackups is a daily backup of everything a service has, or none.
type AppBackups struct {
	None bool `json:"-"`
	Hour int  `json:"hour"`
}

// DefaultBackupHour is when backups run if the file doesn't say.
const DefaultBackupHour = 3

func (b *AppBackups) UnmarshalJSON(raw []byte) error {
	var on bool
	if json.Unmarshal(raw, &on) == nil {
		*b = AppBackups{None: !on, Hour: DefaultBackupHour}
		return nil
	}
	p := struct {
		Hour int `json:"hour"`
	}{DefaultBackupHour}
	if err := strictUnmarshal(raw, &p); err != nil {
		return errors.New(`use {"hour": 3}, or false when it needs none`)
	}
	if p.Hour < 0 || p.Hour > 23 {
		return errors.New("hour goes from 0 to 23")
	}
	*b = AppBackups{Hour: p.Hour}
	return nil
}

func (b AppBackups) MarshalJSON() ([]byte, error) {
	if b.None {
		return []byte("false"), nil
	}
	return json.Marshal(map[string]int{"hour": b.Hour})
}

// Key is the service's place on the server.
func (s AppService) Key() string { return s.Project + "." + s.Environment + "." + s.Name }

// SplitExtra takes what isn't part of a spec out of a service of an apps
// file.
func SplitExtra(raw json.RawMessage) (Extra, json.RawMessage, error) {
	var m map[string]json.RawMessage
	var x Extra
	if err := json.Unmarshal(raw, &m); err != nil {
		return x, nil, err
	}
	for _, k := range extraKeys {
		v, ok := m[k]
		if !ok {
			continue
		}
		delete(m, k)
		if string(v) == "null" {
			return x, nil, fmt.Errorf("%s: null says nothing; leave it out", k)
		}
		one, _ := json.Marshal(map[string]json.RawMessage{k: v})
		if err := strictUnmarshal(one, &x); err != nil {
			return x, nil, fmt.Errorf("%s: %w", k, err)
		}
	}
	rest, err := json.Marshal(m)
	return x, rest, err
}

// Fields are the spec's fields a service of an apps file names.
func Fields(raw json.RawMessage) []string {
	_, rest, err := SplitExtra(raw)
	if err != nil {
		return nil
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(rest, &m)
	return slices.Sorted(maps.Keys(m))
}

// ParseApps reads an apps file and checks its shape.
func ParseApps(b []byte) (*AppsFile, error) {
	if err := noDuplicates(b); err != nil {
		return nil, err
	}
	var f AppsFile
	if err := strictUnmarshal(b, &f); err != nil {
		return nil, err
	}
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if !spec.ValidName(f.ID) {
		fail("id: give the file a name of its own, in lowercase letters, digits and dashes; it stays the same for good")
	}
	if f.Panel == "" || strings.ContainsAny(f.Panel, "/ ") {
		fail("panel: the host name of the server's panel, e.g. boatyard.example.com, so that the file can't be applied to another server")
	}
	if f.Apps == nil {
		fail(`apps: list the apps; {} if there are none any more`)
	}
	where := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(f.Apps)) {
		a, at := f.Apps[id], "apps."+id
		if !spec.ValidName(id) {
			fail("apps: %q: use lowercase letters, digits and dashes", id)
			continue
		}
		if !spec.ValidName(a.Project) {
			fail("%s.project: name the project it is in, in lowercase letters, digits and dashes", at)
		}
		if a.Environment == "" {
			a.Environment = "production"
			f.Apps[id] = a
		}
		if !spec.ValidName(a.Environment) {
			fail("%s.environment: %q: use lowercase letters, digits and dashes", at, a.Environment)
		}
		if len(a.Services) == 0 {
			fail("%s.services: name at least one service, or take the app out of the file", at)
		}
		for _, err := range checkInputs(a.Inputs) {
			fail("%s.%w", at, err)
		}
		for _, name := range slices.Sorted(maps.Keys(a.Services)) {
			key := a.Project + "." + a.Environment + "." + name
			if other := where[key]; other != "" {
				fail("%s.services.%s: %s is in %s as well", at, name, key, other)
			}
			where[key] = at
			errs = append(errs, checkAppService(at+".services."+name, name, a.Services[name])...)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &f, nil
}

// hiddenValue is what assistants and read-only sign-ins see instead of a
// secret. In a file it would replace the value it stands for.
const hiddenValue = "<hidden>"

func hiddenIn(at string, v any) (errs []error) {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			errs = append(errs, hiddenIn(at+"."+k, t[k])...)
		}
	case []any:
		for i, x := range t {
			errs = append(errs, hiddenIn(fmt.Sprintf("%s[%d]", at, i), x)...)
		}
	case string:
		if t == hiddenValue {
			errs = append(errs, fmt.Errorf("%s: %s only stands for a value; write the value, or leave it out and it stays as it is in Boatyard", at, hiddenValue))
		}
	}
	return errs
}

func checkAppService(at, name string, raw json.RawMessage) []error {
	var all any
	if json.Unmarshal(raw, &all) == nil {
		if errs := hiddenIn(at, all); len(errs) > 0 {
			return errs
		}
	}
	x, rest, err := SplitExtra(raw)
	if err != nil {
		return []error{fmt.Errorf("%s: %w", at, err)}
	}
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(at+": "+format, a...)) }
	var sp spec.Service
	_ = json.Unmarshal(rest, &sp)
	if x.ImageTag != "" && x.ImageTag != TagFromDeploys {
		fail(`imageTag: the only choice is "deploy"; otherwise leave it out and put the tag in image`)
	}
	if x.DeploysPickTag() && sp.Image == "" {
		fail("imageTag needs an image")
	}
	src := Source{}
	switch x.Source {
	case "":
	case SourceUpload:
		src.Repo = uploadWaiting
		if sp.Git != nil || sp.Image != "" || sp.Compose != nil {
			fail(`source "upload" can't go with git, image or compose`)
		}
		if sp.AutoDeploy {
			fail(`autoDeploy needs a repository, and source is "upload"`)
		}
	default:
		fail(`source: the only choice is "upload"; otherwise leave it out and name image or git.repo`)
	}
	if sp.Git != nil && strings.HasPrefix(sp.Git.Repo, uploadPrefix) {
		fail(`git.repo can't name an upload; use "source": "upload"`)
	}
	if x.RenamedFrom != nil && *x.RenamedFrom != "" && !spec.ValidName(*x.RenamedFrom) {
		fail("renamedFrom: %q is not a service name", *x.RenamedFrom)
	}
	for _, s := range secretsIn(&sp) {
		fail("%s", s)
	}
	for _, err := range checkService(at, name, rest, src) {
		if errors.Is(err, errNoSource) {
			err = fmt.Errorf(`%s: say where it comes from: image, git.repo, or "source": "upload" for a folder you send`, at)
		}
		errs = append(errs, err)
	}
	return errs
}

// secretsIn names the secrets a file holds in plain sight. Boatyard makes
// these itself, or takes them from inputs.
func secretsIn(sp *spec.Service) []string {
	var out []string
	sp.Upgrade()
	if db := sp.Database; db != nil {
		if db.Password != "" {
			out = append(out, "database.password: leave it out, Boatyard makes and keeps it")
		}
		for _, d := range db.Databases {
			if d.Password != "" {
				out = append(out, "database.databases: leave out the password of "+d.Name+", Boatyard makes and keeps it")
			}
		}
		if db.Volume != "" {
			out = append(out, "database.volume: leave it out, Boatyard keeps track of it")
		}
	}
	if b := sp.Bucket; b != nil && (b.SecretKey != "" || b.AccessKey != "") {
		out = append(out, "bucket: leave out accessKey and secretKey, Boatyard makes and keeps them")
	}
	if sp.Build != nil {
		for _, k := range slices.Sorted(maps.Keys(sp.Build.Secrets)) {
			if !strings.Contains(sp.Build.Secrets[k], "${{") {
				out = append(out, fmt.Sprintf("build.secrets.%s: a secret can't be in the file; use an input: ${{env.%s}}", k, k))
			}
		}
	}
	for _, f := range sp.Files {
		if f.Secret {
			out = append(out, fmt.Sprintf("files: %s is secret, so it can't be in the file; add it to the service in the panel", f.Target))
		}
	}
	return out
}

var secretName = regexp.MustCompile(`(?i)(SECRET|PASSWORD|PASSWD|TOKEN|PRIVATE_?KEY|API_?KEY|ACCESS_?KEY|CREDENTIAL)`)

// LooksSecret names the variables of a service that seem to hold a secret
// as it is, for a warning.
func LooksSecret(env map[string]string) []string {
	var out []string
	for k, v := range env {
		if secretName.MatchString(k) && len(v) >= 8 && !strings.Contains(v, "${{") && !strings.ContainsAny(v, "/ ") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// List is every service of the file, databases and buckets first.
func (f *AppsFile) List() []AppService {
	var out []AppService
	for _, id := range slices.Sorted(maps.Keys(f.Apps)) {
		a := f.Apps[id]
		one := File{Services: a.Services}
		for _, name := range one.Names() {
			x, rest, _ := SplitExtra(a.Services[name])
			sp, _, err := Overlay(nil, rest, Source{Repo: uploadWaiting}, nil)
			v := AppService{App: id, Project: a.Project, Environment: a.Environment, Name: name, Raw: a.Services[name], Spec: rest, Extra: x}
			if err == nil {
				v.Kind = sp.Kind
			}
			out = append(out, v)
		}
	}
	data := func(v AppService) int {
		if v.Kind == spec.KindDatabase || v.Kind == spec.KindBucket {
			return 0
		}
		return 1
	}
	sort.SliceStable(out, func(i, j int) bool { return data(out[i]) < data(out[j]) })
	return out
}

// Become is what service v of an apps file makes of cur, its current spec
// (nil for a new one). was is what the file said about it when it was last
// applied (nil: never): what it said then and no longer does is taken away
// again. What only people can set (host access, secrets, Tailscale…) stays.
// repository compares images without their tags.
func (v AppService) Become(cur *spec.Service, was json.RawMessage, repository func(string) string) (*spec.Service, error) {
	raw, src := v.Spec, Source{}
	if v.Uploaded() {
		src.Repo = uploadWaiting
		if cur != nil && cur.Git != nil && strings.HasPrefix(cur.Git.Repo, uploadPrefix) {
			src.Repo = cur.Git.Repo
		}
	}
	base := cur
	if cur != nil {
		var err error
		if base, err = forget(cur, was, v.Raw); err != nil {
			return nil, err
		}
		if v.DeploysPickTag() && cur.Image != "" {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, err
			}
			var image string
			_ = json.Unmarshal(m["image"], &image)
			if repository(image) == repository(cur.Image) {
				m["image"], _ = json.Marshal(cur.Image)
				raw, _ = json.Marshal(m)
			}
		}
	}
	sp, _, err := Overlay(base, raw, src, nil)
	if err != nil || cur == nil {
		return sp, err
	}
	keepHandMade(cur, sp, raw)
	return sp, nil
}

// forget takes out of cur what the file said before and says no longer.
func forget(cur *spec.Service, was, now json.RawMessage) (*spec.Service, error) {
	b, err := json.Marshal(cur)
	if err != nil {
		return nil, err
	}
	var out spec.Service
	if was == nil {
		err = json.Unmarshal(b, &out)
		return &out, err
	}
	_, was, err = SplitExtra(was)
	if err != nil {
		return nil, err
	}
	_, now, err = SplitExtra(now)
	if err != nil {
		return nil, err
	}
	var base, old, new map[string]json.RawMessage
	for raw, into := range map[*json.RawMessage]*map[string]json.RawMessage{ptr(b): &base, &was: &old, &now: &new} {
		if err := json.Unmarshal(*raw, into); err != nil {
			return nil, err
		}
	}
	for k := range old {
		if k == "env" || k == "kind" {
			continue
		}
		if _, still := new[k]; !still {
			delete(base, k)
		}
	}
	env := func(m map[string]json.RawMessage) map[string]string {
		var e map[string]string
		_ = json.Unmarshal(m["env"], &e)
		return e
	}
	left, still := env(base), env(new)
	for k := range env(old) {
		if _, ok := still[k]; !ok {
			delete(left, k)
		}
	}
	if len(left) > 0 {
		base["env"], _ = json.Marshal(left)
	} else {
		delete(base, "env")
	}
	b, _ = json.Marshal(base)
	err = json.Unmarshal(b, &out)
	return &out, err
}

func ptr(b []byte) *json.RawMessage { r := json.RawMessage(b); return &r }

// keepHandMade puts back what the file can't say, where naming a field
// replaced the whole of it, and the names of data that is there already,
// which would otherwise follow the service's name.
func keepHandMade(cur, sp *spec.Service, raw json.RawMessage) {
	sp.Volumes = keepHostMounts(cur.Volumes, sp.Volumes)
	for _, f := range cur.Files {
		if f.Secret && !slices.ContainsFunc(sp.Files, func(o spec.File) bool { return o.Target == f.Target && o.Service == f.Service }) {
			sp.Files = append(sp.Files, f)
		}
	}
	if cur.Compose != nil && sp.Compose != nil {
		sp.Compose.Host, sp.Compose.Project = cur.Compose.Host, cur.Compose.Project
	}
	if cur.Build != nil && len(cur.Build.Secrets) > 0 && (sp.Git != nil || sp.Build != nil) {
		if sp.Build == nil {
			sp.Build = &spec.Build{}
		}
		if sp.Build.Secrets == nil {
			sp.Build.Secrets = cur.Build.Secrets
		}
	}
	if cur.Database != nil && sp.Database != nil {
		sp.Database.Volume = cur.Database.Volume
		if sp.Database.Database == "" {
			sp.Database.Database = cur.Database.Database
		}
		if sp.Database.User == "" {
			sp.Database.User = cur.Database.User
		}
		for i := range sp.Database.Databases {
			d := &sp.Database.Databases[i]
			for _, o := range cur.Database.Databases {
				if o.Name == d.Name && d.User == "" {
					d.User = o.User
				}
			}
		}
	}
	if cur.Bucket != nil && sp.Bucket != nil {
		if sp.Bucket.Name == "" {
			sp.Bucket.Name = cur.Bucket.Name
		}
		if sp.Bucket.Version == "" {
			sp.Bucket.Version = cur.Bucket.Version
		}
	} else if cur.Bucket != nil && sp.Kind == spec.KindBucket {
		b := *cur.Bucket
		b.Quota = 0
		sp.Bucket = &b
	}
}

// noDuplicates refuses a key given twice in one object: the first would be
// dropped without a word, and with it an app or a service.
func noDuplicates(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	var value func(at string) error
	value = func(at string) error {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return err
				}
				key, _ := k.(string)
				if seen[key] {
					return fmt.Errorf("%s%s is there twice", at, key)
				}
				seen[key] = true
				if err := value(at + key + "."); err != nil {
					return err
				}
			}
		case json.Delim('['):
			for d.More() {
				if err := value(at); err != nil {
					return err
				}
			}
		default:
			return nil
		}
		_, err = d.Token()
		return err
	}
	if err := value(""); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("the file is empty or ends too early")
		}
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there is something after the end of the file's JSON")
	}
	return nil
}
