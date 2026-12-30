package engine

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/build"
	dockerimage "github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"

	"boatyard/internal/mesh"
)

// Every build leaves an image (boatyard/<project>-<env>-<name>:<sha>-r<rev>)
// and build cache behind, and every new version of a downloaded image leaves
// the one before. Left alone, they fill the disk. Cleanup keeps the image
// each service runs plus the newest few before it (for quick rollbacks) and
// removes the rest: images Boatyard built, and those it downloaded (see
// images.go). Then it drops dangling images and trims the build cache.

// PruneReport says what a cleanup removed.
type PruneReport struct {
	ImagesRemoved []string `json:"imagesRemoved"`
	// SpaceReclaimed is by how much the disk got emptier, measured before and
	// after. Docker's own figures don't add up: they count layers and build
	// cache that images share more than once.
	SpaceReclaimed uint64   `json:"spaceReclaimed"`
	Errors         []string `json:"errors,omitempty"`
	// The registry that carries images to other servers.
	RegistryRemoved   int    `json:"registryRemoved"`
	RegistryReclaimed uint64 `json:"registryReclaimed"`
}

const (
	// cacheAge is how long build cache stays that no build uses.
	cacheAge = 7 * 24 * time.Hour
	// The build cache may take a tenth of the disk, within these bounds. Age
	// alone doesn't hold it: a service that is deployed several times a day
	// leaves a week of builds.
	cacheMin     = 2 << 30
	cacheMax     = 20 << 30
	cacheUnknown = 5 << 30 // the size of the disk isn't known
)

// cacheLimit is how much build cache stays on a disk of total bytes.
func cacheLimit(total uint64) int64 {
	if total == 0 {
		return cacheUnknown
	}
	return int64(min(max(total/10, cacheMin), cacheMax))
}

// dockerUse is what Docker keeps for images and builds.
type dockerUse struct {
	images     []dockerimage.Summary
	imageBytes int64 // layers that images share count once
	cache      []build.CacheRecord
	cacheBytes int64 // without what is also a layer of an image, about
	// twice: build cache has its own unpacked copy of what is also a layer of
	// an image (Docker's containerd image store). The older store has one.
	twice bool
}

func (u dockerUse) total() int64 { return u.imageBytes + u.cacheBytes }

func (e *Engine) dockerUse(ctx context.Context) (dockerUse, error) {
	info, err := e.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return dockerUse{}, err
	}
	du, err := e.docker.DiskUsage(ctx, client.DiskUsageOptions{Images: true, BuildCache: true, Verbose: true})
	if err != nil {
		return dockerUse{}, err
	}
	u := dockerUse{images: du.Images.Items, imageBytes: du.Images.TotalSize, cache: du.BuildCache.Items, twice: mergesLayers(info.Info.DriverStatus)}
	for _, c := range u.cache {
		least, most := cacheTakes(c, u.twice)
		// Layers pack to about half, so of packed and unpacked together the
		// unpacked copy is between a half and all: mostly near 3/4.
		u.cacheBytes += (least + most) / 2
	}
	return u, nil
}

// cacheTakes is what removing a cache record frees, at least and at most.
// Docker says how much its packed and unpacked copies take together. When an
// image has the layer too ("shared"), the packed copy is the image's as well,
// and the unpacked one is the cache's own, unless the layer was downloaded:
// then both use the same. Docker doesn't say how big each copy is, but packed
// is hardly ever the bigger one.
func cacheTakes(c build.CacheRecord, twice bool) (least, most int64) {
	switch {
	case !c.Shared:
		return c.Size, c.Size
	case !twice || strings.HasPrefix(c.Description, "pulled from "):
		return 0, 0
	}
	return c.Size / 2, c.Size
}

// cacheToRemove picks the build cache to delete, in an order that works: a
// record goes only after all that build on it. First what no build used for
// cacheAge and what is in drop, then what was used the longest ago until at
// most limit is left. freed is how much that frees at least.
func cacheToRemove(cache []build.CacheRecord, twice bool, drop map[string]bool, limit int64, now time.Time) (ids []string, freed int64) {
	type record struct {
		build.CacheRecord
		used        time.Time
		least, most int64
	}
	var left int64
	recs := make([]record, 0, len(cache))
	children := map[string]int{}
	for _, c := range cache {
		r := record{CacheRecord: c, used: c.CreatedAt}
		if c.LastUsedAt != nil {
			r.used = *c.LastUsedAt
		}
		r.least, r.most = cacheTakes(c, twice)
		left += r.most
		recs = append(recs, r)
		for _, p := range c.Parents {
			children[p]++
		}
	}
	slices.SortStableFunc(recs, func(a, b record) int { return a.used.Compare(b.used) })
	gone := map[string]bool{}
	// next removes the longest unused record that nothing builds on and ok allows.
	next := func(ok func(record) bool) bool {
		for _, r := range recs {
			if gone[r.ID] || r.InUse || children[r.ID] > 0 || !ok(r) {
				continue
			}
			gone[r.ID] = true
			ids = append(ids, r.ID)
			freed += r.least
			left -= r.most
			for _, p := range r.Parents {
				children[p]--
			}
			return true
		}
		return false
	}
	// What an image has too doesn't get too old: the next build may use it.
	for next(func(r record) bool { return drop[r.ID] || !r.Shared && now.Sub(r.used) > cacheAge }) {
	}
	for left > limit && next(func(r record) bool { return !r.Shared || r.most > 0 }) {
	}
	return ids, freed
}

// trimCache deletes the build cache that cacheToRemove picks. Docker's own
// limit leaves out all that an image has too, though it takes up space.
func (e *Engine) trimCache(ctx context.Context, drop map[string]bool, limit int64) error {
	u, err := e.dockerUse(ctx)
	if err != nil {
		return err
	}
	ids, _ := cacheToRemove(u.cache, u.twice, drop, limit, time.Now())
	// Several at once, but no longer than a URL may be. What a build uses by
	// now stays: Docker skips it.
	for part := range slices.Chunk(ids, 100) {
		opts := client.BuildCachePruneOptions{All: true, Filters: make(client.Filters).Add("id", `"^(`+strings.Join(part, "|")+`)$"`)}
		if _, err := e.docker.BuildCachePrune(ctx, opts); err != nil {
			return err
		}
	}
	return nil
}

// sharedCache are the cache records whose layer an image has too.
func sharedCache(cache []build.CacheRecord) map[string]bool {
	out := map[string]bool{}
	for _, c := range cache {
		if c.Shared {
			out[c.ID] = true
		}
	}
	return out
}

type builtImage struct {
	Tag     string
	Repo    string
	Created int64
	Size    int64
}

// imagesToRemove picks built images to delete: per repository, everything
// but the images in use and the keep newest; for repositories no service
// owns any more, everything but images in use.
func imagesToRemove(images []builtImage, inUse map[string]bool, owned map[string]bool, keep int) []builtImage {
	byRepo := map[string][]builtImage{}
	for _, im := range images {
		byRepo[im.Repo] = append(byRepo[im.Repo], im)
	}
	var out []builtImage
	for repo, ims := range byRepo {
		sort.Slice(ims, func(i, j int) bool {
			if ims[i].Created != ims[j].Created {
				return ims[i].Created > ims[j].Created
			}
			return ims[i].Tag > ims[j].Tag
		})
		n := keep
		if !owned[repo] {
			n = 0
		}
		// An image shipped to another server has a second name here, the
		// registry's: both stay or go, and count as one.
		used, kept := map[string]bool{}, map[string]bool{}
		for _, im := range ims {
			if inUse[im.Tag] {
				used[strings.TrimPrefix(im.Tag, mesh.Registry+"/")] = true
			}
		}
		for _, im := range ims {
			name := strings.TrimPrefix(im.Tag, mesh.Registry+"/")
			switch {
			case used[name], kept[name]:
			case len(kept) < n:
				kept[name] = true
			default:
				out = append(out, im)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tag < out[j].Tag })
	return out
}

// PruneImages removes old images and unused build cache, on every server.
// keep is how many images to keep per service besides the running one.
func (e *Engine) PruneImages(ctx context.Context, keep int) (PruneReport, error) {
	rep := PruneReport{ImagesRemoved: []string{}}
	if e == e.main {
		for _, v := range e.allViews(ctx)[1:] {
			r, err := v.PruneImages(ctx, keep)
			if err != nil {
				rep.Errors = append(rep.Errors, v.serverName(ctx)+": "+err.Error())
				continue
			}
			rep.ImagesRemoved = append(rep.ImagesRemoved, r.ImagesRemoved...)
			rep.Errors = append(rep.Errors, r.Errors...)
			rep.SpaceReclaimed += r.SpaceReclaimed
		}
	}
	before, err := e.dockerUse(ctx)
	if err != nil {
		return rep, err
	}
	judged, err := e.judgeImages(ctx, before.images, keep)
	if err != nil {
		return rep, err
	}
	was, disk, measured := e.diskSpace(ctx)
	for _, im := range judged {
		for _, name := range im.remove {
			if !im.built {
				if e.imageWanted(ctx, name) { // deployed again in the meantime
					continue
				}
			}
			if _, err := e.docker.ImageRemove(ctx, name, client.ImageRemoveOptions{PruneChildren: true}); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", name, err))
				continue
			}
			rep.ImagesRemoved = append(rep.ImagesRemoved, name)
		}
	}
	if _, err := e.docker.ImagePrune(ctx, client.ImagePruneOptions{Filters: make(client.Filters).Add("dangling", "true")}); err != nil {
		rep.Errors = append(rep.Errors, "dangling images: "+err.Error())
	}
	// The cache of the images that are gone now goes too: it would keep a copy
	// of them.
	dead := sharedCache(before.cache)
	after, err := e.dockerUse(ctx)
	if err == nil {
		for id := range sharedCache(after.cache) {
			delete(dead, id)
		}
		err = e.trimCache(ctx, dead, cacheLimit(disk))
	}
	if err != nil {
		rep.Errors = append(rep.Errors, "build cache: "+err.Error())
	}
	if is, _, ok := e.diskSpace(ctx); measured && ok {
		// What others write in the meantime makes it less, and what they
		// delete can't make it more than there was.
		rep.SpaceReclaimed += min(was-min(is, was), uint64(before.total()))
	} else {
		rep.Errors = append(rep.Errors, "couldn't measure how much was freed")
	}
	if after, err := e.docker.ImageList(ctx, client.ImageListOptions{}); err == nil {
		e.forgetImages(ctx, after.Items)
	}
	if e == e.main {
		n, freed, err := e.cleanRegistry(ctx)
		if err != nil {
			rep.Errors = append(rep.Errors, "registry: "+err.Error())
		}
		rep.RegistryRemoved, rep.RegistryReclaimed = n, freed
	}
	e.log.Info("image cleanup", "removed", len(rep.ImagesRemoved), "reclaimed", rep.SpaceReclaimed, "errors", len(rep.Errors))
	return rep, nil
}

// DockerRootDir is where Docker keeps images and volumes, for disk alerts.
func (e *Engine) DockerRootDir(ctx context.Context) string {
	res, err := e.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ""
	}
	return res.Info.DockerRootDir
}
