package engine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/build"
	dockerimage "github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
	"github.com/moby/moby/client/pkg/versions"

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
	images      []dockerimage.Summary
	imageBytes  int64 // layers that images share count once
	cache       []build.CacheRecord
	cacheBytes  int64 // without what is also a layer of an image
	unusedCache int64 // of it, what no build used for cacheAge
}

func (u dockerUse) total() int64 { return u.imageBytes + u.cacheBytes }

func (e *Engine) dockerUse(ctx context.Context) (dockerUse, error) {
	du, err := e.docker.DiskUsage(ctx, client.DiskUsageOptions{Images: true, BuildCache: true, Verbose: true})
	if err != nil {
		return dockerUse{}, err
	}
	u := dockerUse{images: du.Images.Items, imageBytes: du.Images.TotalSize, cache: du.BuildCache.Items}
	for _, c := range u.cache {
		if c.Shared {
			continue
		}
		u.cacheBytes += c.Size
		if !c.InUse && c.LastUsedAt != nil && time.Since(*c.LastUsedAt) > cacheAge {
			u.unusedCache += c.Size
		}
	}
	return u, nil
}

// trimCache drops build cache that is old, and then what was used the
// longest ago until limit is left.
func (e *Engine) trimCache(ctx context.Context, limit int64) error {
	if _, err := e.docker.BuildCachePrune(ctx, client.BuildCachePruneOptions{Filters: make(client.Filters).Add("until", cacheAge.String())}); err != nil {
		return err
	}
	// Without a limit it understands, Docker would drop all of it.
	opts := client.BuildCachePruneOptions{MaxUsedSpace: limit}
	if versions.LessThan(e.docker.ClientVersion(), "1.48") {
		opts = client.BuildCachePruneOptions{ReservedSpace: limit}
	}
	_, err := e.docker.BuildCachePrune(ctx, opts)
	return err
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
				// Deployed again in the meantime, or not to be had again.
				if e.imageWanted(ctx, name) || !e.downloadable(ctx, im.Summary, name) {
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
	if err := e.trimCache(ctx, cacheLimit(disk)); err != nil {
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
