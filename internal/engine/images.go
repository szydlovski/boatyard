package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/distribution/reference"
	dockerimage "github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"

	"boatyard/internal/mesh"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// Downloaded images. Others may use the same Docker, so the cleanup removes
// only images that Boatyard itself brought here: those its services ran, and
// those it wrote down when it downloaded them. And only when the registry
// still has exactly that image, as one that was built or loaded on the server
// by hand could not be had again.

// notedImage is an image Boatyard asked Docker for.
type notedImage struct {
	Server string `json:"server,omitempty"` // id
	Ref    string `json:"ref"`              // as imageRef writes it
	// Service is the compose stack that names it; apps and databases have
	// their images in their history.
	Service string    `json:"service,omitempty"`
	At      time.Time `json:"at"`
}

const (
	notedKey = "engine.images"
	// imageGrace is how long an image stays after Boatyard asked for it: a
	// deploy may be about to start it.
	imageGrace = 24 * time.Hour
)

// imageRef writes an image reference as Docker lists it: "nginx" and
// "docker.io/library/nginx:latest" are both "nginx:latest", and one with a
// digest is "nginx@sha256:…", whatever its tag. "" when it isn't one.
func imageRef(ref string) string {
	n, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ""
	}
	if d, ok := n.(reference.Digested); ok {
		return reference.FamiliarName(n) + "@" + d.Digest().String()
	}
	return reference.FamiliarString(reference.TagNameOnly(n))
}

// builtHere: Boatyard built the image, on the main server.
func builtHere(ref string) bool {
	return strings.HasPrefix(strings.TrimPrefix(ref, mesh.Registry+"/"), "boatyard/")
}

func (e *Engine) notedImages(ctx context.Context) []notedImage {
	var out []notedImage
	if b, err := e.st.Setting(ctx, notedKey); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// noteImages writes down that Boatyard asked for images on this view's server.
func (e *Engine) noteImages(ctx context.Context, serviceID string, refs ...string) {
	now := time.Now().UTC()
	var add []notedImage
	for _, r := range refs {
		if r = imageRef(r); r != "" && !builtHere(r) {
			add = append(add, notedImage{Server: e.server, Ref: r, Service: serviceID, At: now})
		}
	}
	e.editNoted(ctx, func(all []notedImage) []notedImage { return mergeNoted(all, add) })
}

// mergeNoted adds images to the list; one that is there gets the later time.
func mergeNoted(all, add []notedImage) []notedImage {
	for _, a := range add {
		i := slices.IndexFunc(all, func(n notedImage) bool {
			return n.Server == a.Server && n.Ref == a.Ref && n.Service == a.Service
		})
		if i < 0 {
			all = append(all, a)
		} else if a.At.After(all[i].At) {
			all[i].At = a.At
		}
	}
	return all
}

func (e *Engine) editNoted(ctx context.Context, fn func([]notedImage) []notedImage) {
	e.imagesMu.Lock()
	defer e.imagesMu.Unlock()
	was := e.notedImages(ctx)
	now := fn(slices.Clone(was))
	if slices.Equal(was, now) {
		return
	}
	b, _ := json.Marshal(now)
	if err := e.st.SetSetting(context.WithoutCancel(ctx), notedKey, b); err != nil {
		e.log.Warn("write down downloaded images", "err", err)
	}
}

// forgetImages drops the notes of images that are no longer on this view's
// server (there is what Docker has), and those of servers that were removed.
func (e *Engine) forgetImages(ctx context.Context, there []dockerimage.Summary) {
	names := map[string]bool{}
	for _, im := range there {
		for _, n := range imageNames(im) {
			names[n] = true
		}
	}
	known := map[string]bool{"": true}
	servers, err := e.st.RemoteServers(ctx)
	if err != nil {
		return
	}
	for _, s := range servers {
		known[s.ID] = true
	}
	e.editNoted(ctx, func(all []notedImage) []notedImage {
		return slices.DeleteFunc(all, func(n notedImage) bool {
			return !known[n.Server] || n.Server == e.server && !names[n.Ref] && time.Since(n.At) > imageGrace
		})
	})
}

// imageWanted: Boatyard asked for the image a moment ago.
func (e *Engine) imageWanted(ctx context.Context, ref string) bool {
	return slices.ContainsFunc(e.notedImages(ctx), func(n notedImage) bool {
		return n.Server == e.server && n.Ref == ref && time.Since(n.At) < imageGrace
	})
}

// downloadable: the registry the image came from still has exactly this one.
// When in doubt it hasn't.
func (e *Engine) downloadable(ctx context.Context, im dockerimage.Summary, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	repo := ImageRepository(name)
	for _, d := range im.RepoDigests {
		if ImageRepository(d) != repo {
			continue
		}
		if _, err := e.main.docker.DistributionInspect(ctx, d, client.DistributionInspectOptions{EncodedRegistryAuth: e.encodedAuth(ctx, name)}); err == nil {
			return true
		}
	}
	return false
}

// imageNames are the names Docker has for an image: its tags, or the digests
// it was asked for by.
func imageNames(im dockerimage.Summary) []string {
	named := func(n string) bool { return !strings.Contains(n, "<none>") }
	var out []string
	for _, t := range im.RepoTags {
		if named(t) {
			out = append(out, t)
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, d := range im.RepoDigests {
		if named(d) {
			out = append(out, d)
		}
	}
	return out
}

// Why an image is on the server.
const (
	ImageUsed      = "used"      // a container has it
	ImageKept      = "kept"      // a service or Boatyard needs it, or it is there for a rollback
	ImageRemovable = "removable" // the next cleanup removes it
	ImageOther     = "other"     // unused, and not Boatyard's or in no registry
)

type judgedImage struct {
	dockerimage.Summary
	names  []string
	state  string
	usedBy []string // services (project.environment.name) or containers
	built  bool     // by Boatyard
	remove []string // the names to remove
}

// imageHistory is what Boatyard knows about the images of one server.
type imageHistory struct {
	ours map[string]bool // it brought them here
	need map[string]bool // and they stay
	live map[string]bool // built images that serve
	own  map[string]bool // repositories of built images that a service has
}

// newest adds the first n different images of refs (newest first) to need,
// and all of them to ours.
func (h *imageHistory) newest(refs []string, n int) {
	seen := map[string]bool{}
	for _, r := range refs {
		h.ours[r] = true
		if !seen[r] && len(seen) < n {
			seen[r] = true
			h.need[r] = true
		}
	}
}

// ownImages are those Boatyard itself runs, or uses for its work.
func (e *Engine) ownImages() []string {
	return []string{e.cfg.CaddyImage, volumeHelperImage, RailpackImage, CloudflaredImage, RegistryImage}
}

// runsHere: the service runs on this view's server, or its next deploy will.
func (e *Engine) runsHere(ctx context.Context, s store.Service) bool {
	if e.Placement(s.ID) == e.server {
		return true
	}
	if s.Spec == nil {
		return false
	}
	id, err := e.ServerID(ctx, s.Spec.Server)
	return err != nil || id == e.server
}

func (e *Engine) imageHistory(ctx context.Context, svcs []store.Service, keep int) (*imageHistory, error) {
	h := &imageHistory{ours: map[string]bool{}, need: map[string]bool{}, live: map[string]bool{}, own: map[string]bool{}}
	need := func(ref string) {
		if ref = imageRef(ref); ref != "" {
			h.need[ref] = true
		}
	}
	for _, r := range e.ownImages() {
		need(r)
	}
	exists := map[string]bool{}
	for _, s := range svcs {
		exists[s.ID] = true
		h.own[imageRepo(s)] = true
		if builtHere(s.LiveImage) {
			h.live[s.LiveImage] = true
		}
		full, err := e.st.Service(ctx, s.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue // deleted meanwhile
		}
		if err != nil {
			return nil, err
		}
		if !e.runsHere(ctx, full) {
			continue // another server has its images
		}
		revs, err := e.st.Revisions(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		var ran []string
		add := func(ref string) {
			if ref == "" || builtHere(ref) || strings.HasPrefix(ref, SitePrefix) || IsSharedDeploy(ref) {
				return
			}
			if ref = imageRef(ref); ref != "" {
				ran = append(ran, ref)
			}
		}
		add(s.LiveImage)
		for _, r := range revs {
			add(r.Image)
		}
		h.newest(ran, keep+1)
		if sp := full.Spec; sp != nil { // what the next deploy or start needs
			need(sp.Image)
			if sp.Kind == spec.KindDatabase && sp.Database != nil {
				need(sp.Database.Image())
			}
			if sp.Kind == spec.KindBucket && sp.Bucket != nil {
				need(sp.Bucket.Image())
			}
		}
	}
	noted := e.notedImages(ctx)
	slices.SortStableFunc(noted, func(a, b notedImage) int { return b.At.Compare(a.At) })
	stacks := map[string][]string{} // stack and repository → its images, newest first
	for _, n := range noted {
		if n.Server != e.server {
			continue
		}
		h.ours[n.Ref] = true
		if time.Since(n.At) < imageGrace {
			h.need[n.Ref] = true
		}
		if exists[n.Service] {
			key := n.Service + " " + ImageRepository(n.Ref)
			stacks[key] = append(stacks[key], n.Ref)
		}
	}
	for _, refs := range stacks {
		h.newest(refs, keep+1)
	}
	return h, nil
}

// serviceNames maps service id → project.environment.name.
func serviceNames(svcs []store.Service) map[string]string {
	out := map[string]string{}
	for _, s := range svcs {
		out[s.ID] = s.Project + "." + s.Environment + "." + s.Name
	}
	return out
}

// judgeImages says of every image on this view's server why it is there.
func (e *Engine) judgeImages(ctx context.Context, list []dockerimage.Summary, keep int) ([]judgedImage, error) {
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return nil, err
	}
	target := serviceNames(svcs)
	ctrs, err := e.docker.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	// Stacks that were deployed before Boatyard wrote images down.
	var running []notedImage
	usedBy := map[string][]string{} // image name or id → who
	for _, c := range ctrs.Items {
		who := target[c.Labels[LabelService]]
		if who == "" {
			who = containerName(c)
		} else if c.Labels["com.docker.compose.project"] != "" {
			if ref := imageRef(c.Image); ref != "" && !builtHere(ref) {
				running = append(running, notedImage{Server: e.server, Ref: ref, Service: c.Labels[LabelService], At: time.Unix(c.Created, 0).UTC()})
			}
		}
		for _, k := range []string{c.Image, imageRef(c.Image), c.ImageID} {
			if k != "" && !slices.Contains(usedBy[k], who) {
				usedBy[k] = append(usedBy[k], who)
			}
		}
	}
	e.editNoted(ctx, func(all []notedImage) []notedImage { return mergeNoted(all, running) })
	h, err := e.imageHistory(ctx, svcs, keep)
	if err != nil {
		return nil, err
	}
	dangling := map[string]bool{}
	if res, err := e.docker.ImageList(ctx, client.ImageListOptions{Filters: make(client.Filters).Add("dangling", "true")}); err == nil {
		for _, im := range res.Items {
			dangling[im.ID] = true
		}
	}
	judged := judge(list, usedBy, dangling, h, keep)
	e.spareLocal(ctx, judged)
	return judged, nil
}

// spareLocal spares the images that are to be removed but that no registry
// has: they could not be had again.
func (e *Engine) spareLocal(ctx context.Context, judged []judgedImage) {
	var g errgroup.Group
	g.SetLimit(8)
	for i := range judged {
		im := &judged[i]
		if im.built || len(im.remove) == 0 {
			continue
		}
		g.Go(func() error {
			im.remove = slices.DeleteFunc(im.remove, func(name string) bool { return !e.downloadable(ctx, im.Summary, name) })
			if im.state == ImageRemovable && len(im.remove) < len(im.names) {
				im.state = ImageOther
			}
			return nil
		})
	}
	_ = g.Wait()
}

func judge(list []dockerimage.Summary, usedBy map[string][]string, dangling map[string]bool, h *imageHistory, keep int) []judgedImage {
	inUse := map[string]bool{}
	for name := range usedBy {
		inUse[name] = true
	}
	for name := range h.live {
		inUse[name] = true
	}
	var built []builtImage
	for _, im := range list {
		for _, tag := range im.RepoTags {
			if repo, _, ok := cutTag(strings.TrimPrefix(tag, mesh.Registry+"/")); ok && builtHere(tag) {
				built = append(built, builtImage{Tag: tag, Repo: repo, Created: im.Created})
			}
		}
	}
	old := map[string]bool{}
	for _, b := range imagesToRemove(built, inUse, h.own, keep) {
		old[b.Tag] = true
	}
	out := make([]judgedImage, 0, len(list))
	for _, im := range list {
		j := judgedImage{Summary: im, names: imageNames(im)}
		for _, k := range append([]string{im.ID}, j.names...) {
			for _, who := range usedBy[k] {
				if !slices.Contains(j.usedBy, who) {
					j.usedBy = append(j.usedBy, who)
				}
			}
		}
		slices.Sort(j.usedBy)
		j.built = slices.ContainsFunc(j.names, builtHere)
		used := len(j.usedBy) > 0 || im.Containers > 0
		var needed bool
		for _, n := range j.names {
			switch {
			case builtHere(n) && old[n], !builtHere(n) && !used && h.ours[n] && !h.need[n]:
				j.remove = append(j.remove, n)
			case builtHere(n) || h.need[n]:
				needed = true
			}
		}
		switch {
		case used:
			j.state = ImageUsed
		case needed:
			j.state = ImageKept
		case len(j.names) > 0 && len(j.remove) == len(j.names), dangling[im.ID]:
			j.state = ImageRemovable
		default:
			j.state = ImageOther
		}
		out = append(out, j)
	}
	slices.SortFunc(out, func(a, b judgedImage) int {
		return cmp.Or(cmp.Compare(b.Size, a.Size), cmp.Compare(a.ID, b.ID))
	})
	return out
}
