package engine

import (
	"bytes"
	"cmp"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"boatyard/internal/store"
)

// What fills a server's disk.

// DiskUse is what is on the disk Docker keeps its data on. Sizes are bytes,
// -1 where nobody could say.
type DiskUse struct {
	MeasuredAt time.Time `json:"measuredAt"`
	// Used and Total are the whole disk's; 0 when they aren't known.
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`

	Images     DiskImages     `json:"images"`
	BuildCache DiskCache      `json:"buildCache"`
	Volumes    DiskVolumes    `json:"volumes"`
	Containers DiskContainers `json:"containers"`
	// Boatyard is its own folder: only on the main server, and only when it
	// is on this disk.
	Boatyard *DiskFolder `json:"boatyard,omitempty"`
	// Other is the rest: the system, other programs, and on other servers
	// also container logs.
	Other int64 `json:"other"`
	// Removable is what a cleanup would free now. It can be more: the cache
	// of the images that go isn't counted.
	Removable int64 `json:"removable"`
}

type DiskImages struct {
	Bytes int64       `json:"bytes"` // layers that images share count once
	Items []DiskImage `json:"items"`
}

type DiskImage struct {
	Names []string `json:"names"` // empty: an image that lost its name
	// Bytes is what only this image has, so what removing it frees; Size
	// is all of it.
	Bytes int64 `json:"bytes"`
	Size  int64 `json:"size"`
	// State: used, kept (a service needs it, or it is there for a
	// rollback), removable (the next cleanup removes it) or other (unused,
	// but it stays: not Boatyard's, or no registry has it).
	State  string   `json:"state"`
	UsedBy []string `json:"usedBy,omitempty"`
}

type DiskCache struct {
	Bytes int64 `json:"bytes"`
	// Limit is what the daily cleanup leaves of it.
	Limit int64 `json:"limit"`
}

type DiskVolumes struct {
	Bytes int64        `json:"bytes"`
	Items []DiskVolume `json:"items"`
}

type DiskVolume struct {
	Name   string   `json:"name"`
	Bytes  int64    `json:"bytes"`
	UsedBy []string `json:"usedBy,omitempty"`
	// Kept: an old copy of a service's data, which Boatyard deletes then.
	Kept      string    `json:"kept,omitempty"` // the service
	KeptUntil time.Time `json:"keptUntil,omitzero"`
}

type DiskContainers struct {
	Bytes int64           `json:"bytes"` // written inside containers, and their logs
	Items []DiskContainer `json:"items"`
}

type DiskContainer struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Bytes   int64  `json:"bytes"` // files written in it, outside volumes
	Logs    int64  `json:"logs"`  // -1: not known (other servers)
}

type DiskFolder struct {
	Path  string     `json:"path"`
	Bytes int64      `json:"bytes"`
	Items []DiskPart `json:"items"`
}

type DiskPart struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// SetStatFS lets the engine ask how full a disk of the main server is:
// free and total bytes of the one that holds path.
func (e *Engine) SetStatFS(fn func(path string) (free, total uint64, err error)) { e.statFS = fn }

// diskSpace is how full the disk with Docker's data is now.
func (e *Engine) diskSpace(ctx context.Context) (used, total uint64, ok bool) {
	if !e.Remote() && e.statFS != nil {
		if free, total, err := e.statFS(e.DockerRootDir(ctx)); err == nil && total > 0 {
			return total - free, total, true
		}
	}
	// A container's own files are on that disk.
	ctx, err := e.withCLI(ctx)
	if err != nil {
		return 0, 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if e.volumeHelper(ctx) != nil {
		return 0, 0, false
	}
	var out bytes.Buffer
	if err := runDocker(ctx, nil, &out, "run", "--rm", "--network", "none", volumeHelperImage, "df", "-Pk", "/"); err != nil {
		return 0, 0, false
	}
	return parseDF(out.String())
}

// parseDF reads the used and usable bytes from what df -Pk prints for one disk.
func parseDF(out string) (used, total uint64, ok bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(lines) < 2 || len(f) < 6 {
		return 0, 0, false
	}
	u, err1 := strconv.ParseUint(f[2], 10, 64)
	avail, err2 := strconv.ParseUint(f[3], 10, 64)
	return u << 10, (u + avail) << 10, err1 == nil && err2 == nil && u+avail > 0
}

// DiskUse measures what fills a server's disk ("" the main one). keep is how
// many images a cleanup keeps for rollbacks.
func (e *Engine) DiskUse(ctx context.Context, serverID string, keep int) (DiskUse, error) {
	x, err := e.on(ctx, serverID)
	if err != nil {
		return DiskUse{}, err
	}
	u, err := x.dockerUse(ctx)
	if err != nil {
		return DiskUse{}, err
	}
	judged, err := x.judgeImages(ctx, u.images, keep)
	if err != nil {
		return DiskUse{}, err
	}
	out := DiskUse{Images: DiskImages{Bytes: u.imageBytes, Items: []DiskImage{}}, BuildCache: DiskCache{Bytes: u.cacheBytes}}
	for _, im := range judged {
		d := DiskImage{Names: im.names, Bytes: im.Size, Size: im.Size, State: im.state, UsedBy: im.usedBy}
		if im.SharedSize > 0 {
			d.Bytes -= im.SharedSize
		}
		if d.Names == nil {
			d.Names = []string{}
		}
		if d.State == ImageRemovable {
			out.Removable += d.Bytes
		}
		out.Images.Items = append(out.Images.Items, d)
	}
	slices.SortStableFunc(out.Images.Items, func(a, b DiskImage) int { return cmp.Compare(b.Bytes, a.Bytes) })
	if err := x.containerUse(ctx, &out); err != nil {
		return DiskUse{}, err
	}
	if !x.Remote() {
		out.Boatyard = x.ownFolder(ctx)
	}
	out.Used, out.Total, _ = x.diskSpace(ctx)
	out.BuildCache.Limit = cacheLimit(out.Total)
	_, freed := cacheToRemove(u.cache, u.twice, nil, out.BuildCache.Limit, time.Now())
	out.Removable += freed
	known := out.Images.Bytes + out.BuildCache.Bytes + out.Volumes.Bytes + out.Containers.Bytes
	if out.Boatyard != nil {
		known += out.Boatyard.Bytes
	}
	if out.Used > 0 {
		out.Other = max(int64(out.Used)-known, 0)
	}
	out.MeasuredAt = time.Now().UTC()
	return out, nil
}

// containerUse adds the volumes and containers.
func (e *Engine) containerUse(ctx context.Context, out *DiskUse) error {
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	names := serviceNames(svcs)
	list, err := e.docker.ContainerList(ctx, client.ContainerListOptions{All: true, Size: true})
	if err != nil {
		return err
	}
	usedBy := map[string][]string{}
	out.Containers.Items = []DiskContainer{}
	for _, c := range list.Items {
		d := DiskContainer{Name: containerName(c), Service: names[c.Labels[LabelService]], Bytes: c.SizeRw, Logs: -1}
		if !e.Remote() {
			d.Logs = e.logSize(ctx, c.ID)
		}
		out.Containers.Bytes += d.Bytes + max(d.Logs, 0)
		out.Containers.Items = append(out.Containers.Items, d)
		who := cmp.Or(d.Service, d.Name)
		for _, m := range c.Mounts {
			if m.Type == "volume" && !slices.Contains(usedBy[m.Name], who) {
				usedBy[m.Name] = append(usedBy[m.Name], who)
			}
		}
	}
	slices.SortStableFunc(out.Containers.Items, func(a, b DiskContainer) int {
		return cmp.Compare(b.Bytes+max(b.Logs, 0), a.Bytes+max(a.Logs, 0))
	})

	kept := map[string]Kept{}
	for _, k := range e.KeptCopies(ctx, "") {
		if k.Server == e.server && !k.External {
			for _, v := range k.Volumes {
				kept[v] = k
			}
		}
	}
	vols, err := e.docker.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return err
	}
	var there []string
	for _, v := range vols.Items {
		there = append(there, v.Name)
	}
	sizes := e.volumeSizes(ctx, there...)
	out.Volumes.Items = []DiskVolume{}
	for _, v := range vols.Items {
		d := DiskVolume{Name: v.Name, Bytes: -1, UsedBy: usedBy[v.Name]}
		if n, ok := sizes[v.Name]; ok {
			d.Bytes = n
		}
		if k, ok := kept[v.Name]; ok {
			d.Kept, d.KeptUntil = k.Service, k.Until
		}
		out.Volumes.Bytes += max(d.Bytes, 0)
		out.Volumes.Items = append(out.Volumes.Items, d)
	}
	slices.SortStableFunc(out.Volumes.Items, func(a, b DiskVolume) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return nil
}

// logSize is what a container's log files take on this server, -1 when they
// can't be read. Docker keeps rotated ones next to the current one.
func (e *Engine) logSize(ctx context.Context, id string) int64 {
	in, err := e.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil || in.Container.LogPath == "" {
		return -1
	}
	files, _ := filepath.Glob(in.Container.LogPath + "*")
	if len(files) == 0 {
		return -1
	}
	var n int64
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			n += onDisk(fi)
		}
	}
	return n
}

// ownFolder measures Boatyard's own folder: backups, published sites,
// uploads, sources. nil when it is on another disk than Docker's data.
func (e *Engine) ownFolder(ctx context.Context) *DiskFolder {
	if !sameFS(e.cfg.DataDir, e.DockerRootDir(ctx)) {
		return nil
	}
	entries, err := os.ReadDir(e.cfg.DataDir)
	if err != nil {
		return nil
	}
	out := &DiskFolder{Path: e.cfg.DataDir, Items: []DiskPart{}}
	rest := int64(0)
	for _, x := range entries {
		n := treeSize(ctx, filepath.Join(e.cfg.DataDir, x.Name()), e.cfg.DataDir)
		out.Bytes += n
		if x.IsDir() && n >= 1<<20 {
			out.Items = append(out.Items, DiskPart{Name: x.Name(), Bytes: n})
		} else {
			rest += n
		}
	}
	slices.SortFunc(out.Items, func(a, b DiskPart) int { return cmp.Compare(b.Bytes, a.Bytes) })
	if rest > 0 {
		out.Items = append(out.Items, DiskPart{Name: "other files", Bytes: rest})
	}
	return out
}

// treeSize adds up the files under root that are on the same disk as base
// (a mounted share isn't).
func treeSize(ctx context.Context, root, base string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil // gone meanwhile, or not readable
		}
		if d.IsDir() {
			if !sameFS(p, base) {
				return filepath.SkipDir
			}
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			n += onDisk(fi)
		}
		return nil
	})
	return n
}
