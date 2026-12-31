package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
)

// Docker can't change the health check of a container, so a shared Postgres
// server made by an older Boatyard gets the current one by being replaced:
// everything is prepared next to it, then it stops and the new container
// starts on the same data volume. All databases on it are away for those few
// seconds, so the API does it at a quiet hour (api/sharedpg.go), not when a
// single database happens to be deployed.
//
// The two extra containers below exist only meanwhile. They say how far a
// replacement got, so that one cut short is finished or undone
// (mendSharedPG). The old container goes only once the new one is healthy.

const (
	// sharedPGNext is the new container until the old one is down.
	sharedPGNext = SharedPGName + "-next"
	// sharedPGOld is the old container until the new one is healthy.
	sharedPGOld = SharedPGName + "-old"
)

// sharedPGUse is held for reading by whatever works with the shared server,
// and for writing while its container is replaced.
var sharedPGUse sync.RWMutex

// sharedPGPatience is how long lockSharedPG waits.
var sharedPGPatience = 10 * time.Second

// lockSharedPG takes sharedPGUse for writing, or says that it can't. It waits
// a moment, because reading the server's size for the panel holds the lock
// too, but not as long as a backup takes. It never queues for the lock: that
// would hold up everyone who reads.
func lockSharedPG(ctx context.Context) bool {
	for end := time.Now().Add(sharedPGPatience); ; {
		if sharedPGUse.TryLock() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// beforeSwap changes the new container's settings, for tests.
var beforeSwap func(*container.Config)

// ErrSharedPGBusy means that a dump, restore or change on the shared server
// is under way.
var ErrSharedPGBusy = errors.New("the shared Postgres server is in use by another operation")

// sharedPGHealth is the server's health check.
func (e *Engine) sharedPGHealth() *container.HealthConfig {
	cfg := &container.Config{Healthcheck: dbHealth(`PGPASSWORD="$POSTGRES_PASSWORD" pg_isready -h 127.0.0.1 -U postgres -d postgres`)}
	e.oldHealth(cfg)
	return cfg.Healthcheck
}

func (e *Engine) sharedPGStale(c container.InspectResponse) bool {
	return c.Config != nil && !reflect.DeepEqual(c.Config.Healthcheck, e.sharedPGHealth())
}

// SharedPGOutdated says whether the shared server runs in a container that an
// older Boatyard made and that should be replaced.
func (e *Engine) SharedPGOutdated(ctx context.Context) bool {
	e = e.main
	c, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{})
	return err == nil && c.Container.State != nil && c.Container.State.Running && e.sharedPGStale(c.Container)
}

// SharedPGUnfinished says whether a replacement was cut short.
func (e *Engine) SharedPGUnfinished(ctx context.Context) bool {
	e = e.main
	if !sharedPGMu.TryLock() {
		return false // someone is at it
	}
	defer sharedPGMu.Unlock()
	for _, name := range []string{sharedPGOld, sharedPGNext} {
		if _, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{}); err == nil {
			return true
		}
	}
	_, upgrading := e.sharedPGUpgrade(ctx)
	return upgrading
}

// MendSharedPG finishes or undoes a replacement that was cut short, and
// starts no new one.
func (e *Engine) MendSharedPG(ctx context.Context, rep *ops.Reporter) error {
	e = e.main
	sharedPGMu.Lock()
	defer sharedPGMu.Unlock()
	return e.mendSharedPG(ctx, rep)
}

// RefreshSharedPG replaces the container if it is outdated. On an error the
// server runs as before, unless the error says otherwise.
func (e *Engine) RefreshSharedPG(ctx context.Context, rep *ops.Reporter) error {
	e = e.main
	sharedPGMu.Lock()
	defer sharedPGMu.Unlock()
	if err := e.mendSharedPG(ctx, rep); err != nil {
		return err
	}
	c, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	if !e.sharedPGStale(c.Container) {
		rep.Logf("the shared Postgres server is up to date")
		return nil
	}
	return e.replaceSharedPG(ctx, rep, c.Container)
}

// replaceSharedPG puts a new container in place of old, with the same image,
// settings, data and networks and the current health check. The caller holds
// sharedPGMu.
func (e *Engine) replaceSharedPG(ctx context.Context, rep *ops.Reporter, old container.InspectResponse) error {
	if old.Config == nil || old.HostConfig == nil || old.NetworkSettings == nil {
		return errors.New("Docker doesn't say how the shared Postgres server is set up")
	}
	rep.Step("Prepare the new container")
	if old.State != nil && old.State.Running {
		// What isn't on disk yet is written while it still serves, so that
		// the stop is short.
		if _, err := e.sharedSQL(ctx, `CHECKPOINT;`, nil); err != nil {
			return err
		}
	}
	if !lockSharedPG(ctx) {
		return ErrSharedPGBusy
	}
	defer sharedPGUse.Unlock()

	cfg, hc := *old.Config, *old.HostConfig
	cfg.Hostname = "" // the old container's id
	cfg.Healthcheck = e.sharedPGHealth()
	hc.LogConfig = logConfig()
	// The very image it runs, also when the tag means a newer one by now.
	if img, err := e.docker.ImageInspect(ctx, cfg.Image); err != nil || img.ID != old.Image {
		cfg.Image = old.Image
	}
	began := time.Now()
	if err := e.swapSharedPG(ctx, rep, old, cfg, hc); err != nil {
		return err
	}
	rep.Logf("shared Postgres server replaced; its databases were away for about %s", time.Since(began).Round(time.Second))
	return nil
}

// swapSharedPG stops the server and starts a new container with these
// settings on the networks of the old one. The caller holds sharedPGMu, and
// sharedPGUse for writing.
func (e *Engine) swapSharedPG(ctx context.Context, rep *ops.Reporter, old container.InspectResponse, cfg container.Config, hc container.HostConfig) error {
	if beforeSwap != nil {
		beforeSwap(&cfg)
	}
	nets := map[string]*network.EndpointSettings{}
	for name, n := range old.NetworkSettings.Networks {
		x := &network.EndpointSettings{}
		if n != nil {
			x.IPAMConfig, x.Links, x.DriverOpts, x.GwPriority = n.IPAMConfig, n.Links, n.DriverOpts, n.GwPriority
			// Older Dockers list the container's own id among its aliases.
			x.Aliases = slices.DeleteFunc(slices.Clone(n.Aliases), func(a string) bool { return strings.HasPrefix(old.ID, a) })
		}
		nets[name] = x
	}
	first := string(hc.NetworkMode)
	if nets[first] == nil {
		first = SharedPGNetwork
	}
	if nets[first] == nil {
		return fmt.Errorf("the shared Postgres server isn't on its network %s", SharedPGNetwork)
	}
	hc.NetworkMode = container.NetworkMode(first)
	res, err := e.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: sharedPGNext, Config: &cfg, HostConfig: &hc,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{first: nets[first]}},
	})
	if err != nil {
		return fmt.Errorf("create the new container: %w", err)
	}
	for _, name := range sortedKeys(nets) {
		if name == first {
			continue
		}
		if _, err := e.docker.NetworkConnect(ctx, name, client.NetworkConnectOptions{Container: res.ID, EndpointConfig: nets[name]}); err != nil {
			return errors.Join(fmt.Errorf("connect the new container to %s: %w", name, err), e.mendSharedPG(context.WithoutCancel(ctx), rep))
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, e.mendSharedPG(context.WithoutCancel(ctx), rep))
	}

	// From here on it is seen through, also when the operation is cancelled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	rep.Step("Switch over")
	err = e.stop(ctx, rep, SharedPGName, sharedPGGrace)
	if err == nil {
		_, err = e.docker.ContainerRename(ctx, SharedPGName, client.ContainerRenameOptions{NewName: sharedPGOld})
	}
	if err == nil {
		_, err = e.docker.ContainerRename(ctx, sharedPGNext, client.ContainerRenameOptions{NewName: SharedPGName})
	}
	// This starts the new container, or the old one again.
	return errors.Join(err, e.mendSharedPG(ctx, rep))
}

// mendSharedPG brings a replacement or an upgrade to an end from wherever it
// stands: with the new container if it runs, or else with the old one. It
// returns an error when the new one didn't make it. The caller holds
// sharedPGMu.
func (e *Engine) mendSharedPG(ctx context.Context, rep *ops.Reporter) error {
	if u, ok := e.sharedPGUpgrade(ctx); ok {
		return e.mendSharedPGUpgrade(ctx, rep, u)
	}
	return e.mendSwap(ctx, rep, nil)
}

// mendSwap does that for the containers. works is called when the new one
// runs, before the old one goes.
func (e *Engine) mendSwap(ctx context.Context, rep *ops.Reporter, works func() error) error {
	exists := func(name string) (bool, error) {
		_, err := e.docker.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			return false, nil
		}
		return err == nil, err
	}
	remove := func(name string) error {
		// Only the nameless volume Postgres 18's image asks for goes along,
		// which is empty: the data is in a volume with a name.
		if _, err := e.docker.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove the container %s: %w", name, err)
		}
		return nil
	}
	start := func() error {
		if err := e.startSettled(ctx, SharedPGName, sharedPGGrace); err != nil {
			return err
		}
		return e.waitHealthy(ctx, rep, SharedPGName, &spec.Service{Kind: spec.KindDatabase})
	}
	old, err := exists(sharedPGOld)
	if err != nil {
		return err
	}
	next, err := exists(sharedPGNext)
	if err != nil {
		return err
	}
	if !old && !next {
		return nil
	}
	cur, err := exists(SharedPGName)
	if err != nil {
		return err
	}
	if next {
		// Never started: the old one hadn't been put away yet.
		if err := remove(sharedPGNext); err != nil {
			return err
		}
	}
	if !old {
		if !cur {
			return nil
		}
		return start()
	}
	var failed error
	if cur {
		if failed = start(); failed == nil {
			if works != nil {
				if err := works(); err != nil {
					return err
				}
			}
			return remove(sharedPGOld)
		}
		e.tailLogs(ctx, rep, SharedPGName, 30)
		// The data must be free before the old one starts.
		if err := e.stop(ctx, rep, SharedPGName, sharedPGGrace); err != nil {
			rep.Logf("warning: %v", err)
		}
		if err := remove(SharedPGName); err != nil {
			return fmt.Errorf("the shared Postgres server is down: the new container didn't start (%w), and it is in the way of the old one: %w", failed, err)
		}
	}
	rep.Logf("going back to the old container")
	_, err = e.docker.ContainerRename(ctx, sharedPGOld, client.ContainerRenameOptions{NewName: SharedPGName})
	if err == nil {
		err = start()
	}
	switch {
	case err != nil && failed != nil:
		return fmt.Errorf("the shared Postgres server is down: the new container didn't start (%w), and neither did the old one: %w", failed, err)
	case err != nil:
		return fmt.Errorf("the shared Postgres server is down: the old container didn't start again: %w", err)
	case failed != nil:
		return fmt.Errorf("the new container didn't start, the old one runs again: %w", failed)
	}
	return nil
}
