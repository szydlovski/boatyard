package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"boatyard/internal/metrics"
	"boatyard/internal/usage"
)

// ContainerStats is one sample of a container's resource use.
type ContainerStats = usage.Container

// Stats samples every container of a service. Only containers that serve
// (the live one, or every compose container) are included.
func (e *Engine) Stats(ctx context.Context, serviceID string) ([]ContainerStats, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			// A server that was just cut off isn't known to be yet.
			cctx, cancel := context.WithTimeout(cctx, 4*time.Second)
			defer cancel()
			return x.Stats(cctx, serviceID)
		}
		ctx = cctx
	}
	cs, err := e.serving(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	out := make([]ContainerStats, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		out[i] = ContainerStats{Name: containerName(c), Service: c.Labels["com.docker.compose.service"], Running: c.State == "running"}
		if !out[i].Running {
			continue
		}
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			e.main.samples.Read(sctx, e.docker, id, &out[i])
		}(i, c.ID)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Service+out[i].Name < out[j].Service+out[j].Name })
	return out, nil
}

// serving returns the containers that make up the running service: the live
// container for apps and databases, all of them for compose stacks.
func (e *Engine) serving(ctx context.Context, serviceID string) ([]container.Summary, error) {
	cs, err := e.containers(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	live := e.Live(serviceID)
	if live == "" {
		return cs, nil // compose: every container belongs to the stack
	}
	for _, c := range cs {
		if containerName(c) == live || c.ID == live {
			return []container.Summary{c}, nil
		}
	}
	return nil, nil
}

func containerName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return c.ID[:12]
}

// Mount is a volume or bind mount of a service's containers.
type Mount struct {
	Kind      string   `json:"kind"` // volume | bind
	Name      string   `json:"name,omitempty"`
	Source    string   `json:"source"`
	Target    string   `json:"target"`
	ReadOnly  bool     `json:"readOnly"`
	Size      int64    `json:"size"` // -1 when unknown
	CreatedAt string   `json:"createdAt,omitempty"`
	Driver    string   `json:"driver,omitempty"`
	Used      []string `json:"usedBy"`
}

// Mounts lists what the service's containers mount. withSize measures the
// volumes, which walks every file; without it they have the size they had
// when somebody last measured, -1 when nobody did.
func (e *Engine) Mounts(ctx context.Context, serviceID string, withSize bool) ([]Mount, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			return x.Mounts(cctx, serviceID, withSize)
		}
		ctx = cctx
	}
	cs, err := e.serving(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Mount{}
	var order []string
	for _, c := range cs {
		who := containerName(c)
		if s := c.Labels["com.docker.compose.service"]; s != "" {
			who = s
		}
		for _, m := range c.Mounts {
			kind := string(m.Type)
			if kind != "volume" && kind != "bind" {
				continue
			}
			key := kind + ":" + m.Name + m.Source + ":" + m.Destination
			if byKey[key] == nil {
				byKey[key] = &Mount{Kind: kind, Name: m.Name, Source: m.Source, Target: m.Destination, ReadOnly: !m.RW, Size: -1, Driver: m.Driver}
				order = append(order, key)
			}
			byKey[key].Used = append(byKey[key].Used, who)
		}
	}
	for _, k := range order {
		m := byKey[k]
		if m.Kind != "volume" {
			continue
		}
		if v, err := e.docker.VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{}); err == nil {
			m.CreatedAt = v.Volume.CreatedAt
		}
	}
	var sizes map[string]int64
	if withSize {
		var want []string
		for _, k := range order {
			if byKey[k].Kind == "volume" {
				want = append(want, byKey[k].Name)
			}
		}
		sizes = e.volumeSizes(ctx, want...)
	} else if s, ok := e.volumeCache().get(volumeSizesStale); ok {
		sizes = s
	}
	for _, k := range order {
		if m := byKey[k]; m.Kind == "volume" {
			if n, ok := sizes[m.Name]; ok {
				m.Size = n
			}
		}
	}
	out := make([]Mount, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

// Shell is an interactive process inside one of a service's containers.
type Shell struct {
	e    *Engine
	id   string
	conn client.HijackedResponse
}

// Containers names the running containers a terminal can open in.
func (e *Engine) Containers(ctx context.Context, serviceID string) ([]string, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			return x.Containers(cctx, serviceID)
		}
		ctx = cctx
	}
	cs, err := e.serving(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range cs {
		if c.State == "running" {
			out = append(out, containerName(c))
		}
	}
	sort.Strings(out)
	return out, nil
}

// OpenShell starts a TTY shell in the named container of a service. It
// prefers bash and falls back to sh.
func (e *Engine) OpenShell(ctx context.Context, serviceID, name string, cols, rows uint) (*Shell, error) {
	{
		x, cctx, err := e.atCLI(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		if x != e {
			return x.OpenShell(cctx, serviceID, name, cols, rows)
		}
		ctx = cctx
	}
	names, err := e.Containers(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errNoLive
	}
	if name == "" {
		name = names[0]
	}
	found := false
	for _, n := range names {
		found = found || n == name
	}
	if !found {
		return nil, errors.New("no running container " + name + " in this service")
	}
	size := client.ConsoleSize{Height: rows, Width: cols}
	cmd := []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"}
	ex, err := e.docker.ExecCreate(ctx, name, client.ExecCreateOptions{
		TTY: true, AttachStdin: true, AttachStdout: true, AttachStderr: true, ConsoleSize: size,
		Env: []string{"TERM=xterm-256color"}, Cmd: cmd,
	})
	if err != nil {
		return nil, err
	}
	att, err := e.docker.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		return nil, err
	}
	return &Shell{e: e, id: ex.ID, conn: att.HijackedResponse}, nil
}

func (s *Shell) Read(p []byte) (int, error)  { return s.conn.Reader.Read(p) }
func (s *Shell) Write(p []byte) (int, error) { return s.conn.Conn.Write(p) }
func (s *Shell) Close() error                { s.conn.Close(); return nil }

func (s *Shell) Resize(ctx context.Context, cols, rows uint) error {
	_, err := s.e.docker.ExecResize(ctx, s.id, client.ExecResizeOptions{Height: rows, Width: cols})
	return err
}

// ExitCode reports how the shell ended, once it has.
func (s *Shell) ExitCode(ctx context.Context) (int, bool) {
	r, err := s.e.docker.ExecInspect(ctx, s.id, client.ExecInspectOptions{})
	if err != nil || r.Running {
		return 0, false
	}
	return r.ExitCode, true
}

var _ io.ReadWriteCloser = (*Shell)(nil)

// Docker measures volumes by walking every one of them, which takes seconds,
// so sizes are cached for a few minutes and shared by concurrent callers.
type volumeSizes struct {
	measuring sync.Mutex

	mu    sync.Mutex
	at    time.Time
	sizes map[string]int64
}

const (
	volumeSizesKeep = 3 * time.Minute
	// volumeSizesStale is how old sizes may be for someone who doesn't wait.
	volumeSizesStale = 24 * time.Hour
)

func (v *volumeSizes) get(keep time.Duration) (map[string]int64, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.sizes, v.sizes != nil && time.Since(v.at) < keep
}

func (e *Engine) volumeCache() *volumeSizes {
	v, _ := e.volSizes.LoadOrStore(e.server, &volumeSizes{})
	return v.(*volumeSizes)
}

// volumeSizes measures the volumes of this view's server, again when one of
// want is newer than the last time. What it can't measure comes from then.
func (e *Engine) volumeSizes(ctx context.Context, want ...string) map[string]int64 {
	v := e.volumeCache()
	v.measuring.Lock()
	defer v.measuring.Unlock()
	if s, ok := v.get(volumeSizesKeep); ok && !slices.ContainsFunc(want, func(n string) bool { _, ok := s[n]; return !ok }) {
		return s
	}
	// Whoever asked may give up; the next one gets the answer.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
	defer cancel()
	du, err := e.docker.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		s, _ := v.get(0)
		return s
	}
	out := map[string]int64{}
	for _, x := range du.Volumes.Items {
		if x.UsageData != nil {
			out[x.Name] = x.UsageData.Size
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.sizes, v.at = out, time.Now()
	return out
}

// Usage is what the main server's Boatyard containers use, summed per
// service, and the services that have a container restarting.
func (e *Engine) Usage(ctx context.Context) (metrics.Containers, error) {
	list, _, err := e.localContainers(ctx)
	if err != nil {
		return metrics.Containers{}, err
	}
	return e.main.samples.Services(ctx, e.docker, list), nil
}

// ServiceAddr is the http:// address of a service's live container on the
// edge network, which boatyard-server reaches directly.
func (e *Engine) ServiceAddr(ctx context.Context, serviceID string, port int) (string, error) {
	if a, ok := e.remoteUpstream(serviceID, e.meshAddrs(ctx)); ok {
		return fmt.Sprintf("http://%s:%d", a, port), nil
	}
	name := e.Live(serviceID)
	if name == "" {
		return "", errNoLive
	}
	in, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	if ip := containerIP(in.Container.NetworkSettings.Networks); ip != "" {
		return fmt.Sprintf("http://%s:%d", ip, port), nil
	}
	return "", errors.New("the container has no address")
}
