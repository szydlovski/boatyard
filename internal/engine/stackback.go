package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"boatyard/internal/ops"
	"boatyard/internal/store"
)

// Going back after a stack's deploy failed. Docker Compose stops and replaces
// the containers of a stack before it knows that the new ones start: one
// service with a port that is taken leaves all of them down. So the stack is
// written down as it runs, and a deploy that fails, or is cancelled, puts
// that back.

// stackCopy is a stack as it was deployed.
type stackCopy struct {
	Rev int `json:"rev"`
	// Used: this runs, not what the stack's folder says, because a later
	// deploy failed.
	Used bool `json:"used,omitempty"`
	// Checked is the compose file as composeHostAccess reads it, and Config
	// all of it with Boatyard's part, ready to run.
	Checked json.RawMessage `json:"checked"`
	Config  json.RawMessage `json:"config"`
	// Images are what the services ran, by id: a tag may have moved on.
	Images map[string]string `json:"images,omitempty"`
}

// stackCopyDir is outside the stack's folder, which the stack may write to.
func (e *Engine) stackCopyDir(serviceID string) string {
	return filepath.Join(e.cfg.DataDir, "stacks", serviceID)
}

func (e *Engine) readStackCopy(serviceID string) *stackCopy {
	b, err := os.ReadFile(filepath.Join(e.stackCopyDir(serviceID), "deployed.json"))
	if err != nil {
		return nil
	}
	var c stackCopy
	if json.Unmarshal(b, &c) != nil || len(c.Config) == 0 {
		return nil
	}
	return &c
}

func (e *Engine) writeStackCopy(serviceID string, c stackCopy) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	dir := e.stackCopyDir(serviceID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeNew(filepath.Join(dir, "deployed.json"), b)
}

// stackBackFile is the file that runs a stack which went back, "" when the
// one in its folder does.
func (e *Engine) stackBackFile(s store.Service) string {
	c := e.readStackCopy(s.ID)
	if c == nil || !c.Used || c.Rev != s.DeployedRevision {
		return ""
	}
	return filepath.Join(e.stackCopyDir(s.ID), "back.json")
}

// copyStack writes down the stack in its folder, which rev runs.
func (e *Engine) copyStack(ctx context.Context, s store.Service, rev int, env []string) error {
	dir, file, err := e.composePaths(s)
	if err != nil {
		return err
	}
	override := filepath.Join(e.composeRoot(s), "boatyard.override.json")
	args := append([]string{"-p", composeProject(s)}, e.composeFileArgs(s, dir, file)...)
	c := stackCopy{Rev: rev}
	if c.Checked, err = composeRead(ctx, dir, env, append(args, "config", "--format", "json", "--no-env-resolution")...); err != nil {
		return err
	}
	if c.Config, err = composeRead(ctx, dir, env, append(args, "-f", override, "config", "--format", "json")...); err != nil {
		return err
	}
	return e.writeStackCopy(s.ID, c)
}

// overrideRev is the revision that the override in a stack's folder is of.
func (e *Engine) overrideRev(s store.Service) string {
	var doc struct {
		Services map[string]struct {
			Labels map[string]string `json:"labels"`
		} `json:"services"`
	}
	b, err := os.ReadFile(filepath.Join(e.composeRoot(s), "boatyard.override.json"))
	if err != nil || json.Unmarshal(b, &doc) != nil {
		return ""
	}
	for _, sv := range doc.Services {
		return sv.Labels[LabelRevision]
	}
	return ""
}

// beforeStack gets ready to go back to what runs of s on x, before a deploy
// changes the stack's folder. s has the spec that is deployed. nil means that
// there is nothing to go back to.
func (x *Engine) beforeStack(ctx context.Context, rep *ops.Reporter, s store.Service, env []string) *stackCopy {
	e := x.main
	if s.DeployedRevision == 0 || e.Placement(s.ID) != x.server {
		return nil
	}
	c := e.readStackCopy(s.ID)
	if c == nil || c.Rev != s.DeployedRevision {
		// Deployed by an older Boatyard: its files are still there.
		if e.overrideRev(s) != fmt.Sprint(s.DeployedRevision) {
			return nil
		}
		if err := e.copyStack(ctx, s, s.DeployedRevision, env); err != nil {
			rep.Logf("if this deploy fails, the stack can't go back by itself: %v", err)
			return nil
		}
		c = e.readStackCopy(s.ID)
	}
	if c == nil {
		return nil
	}
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return nil
	}
	images := map[string]string{}
	for _, ct := range list {
		if name := ct.Labels[composeServiceLabel]; name != "" && ct.State != container.StateCreated {
			images[name] = ct.ImageID
		}
	}
	if len(images) > 0 {
		c.Images = images
		if err := e.writeStackCopy(s.ID, *c); err != nil {
			e.log.Warn("write down a stack's images", "service", s.ID, "err", err)
		}
	}
	return c
}

// backConfig is the copy ready to run: nothing is built or downloaded, and
// moved names the services whose image has another id under its name by now.
func (c *stackCopy) backConfig(moved map[string]bool) ([]byte, error) {
	var doc map[string]json.RawMessage
	var services map[string]map[string]json.RawMessage
	if err := json.Unmarshal(c.Config, &doc); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(doc["services"], &services); err != nil {
		return nil, err
	}
	for name, sv := range services {
		delete(sv, "profiles") // those that are off aren't in it
		if on := map[string]json.RawMessage{}; json.Unmarshal(sv["depends_on"], &on) == nil {
			for dep := range on {
				if services[dep] == nil {
					delete(on, dep)
				}
			}
			sv["depends_on"], _ = json.Marshal(on)
		}
		id := c.Images[name]
		if id == "" {
			continue
		}
		sv["pull_policy"] = json.RawMessage(`"missing"`)
		delete(sv, "build")
		if moved[name] || sv["image"] == nil {
			sv["image"], _ = json.Marshal(id)
			sv["pull_policy"] = json.RawMessage(`"never"`)
		}
	}
	b, err := json.Marshal(services)
	if err != nil {
		return nil, err
	}
	doc["services"] = b
	return json.Marshal(doc)
}

// stackState is what a stack's containers are, to tell whether a deploy
// touched them.
func (x *Engine) stackState(ctx context.Context, s store.Service) (map[string]container.ContainerState, error) {
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return nil, err
	}
	out := map[string]container.ContainerState{}
	for _, c := range list {
		out[c.ID] = c.State
	}
	return out, nil
}

// dropReplacements removes the containers that Compose made to replace ones
// that are still there: started later, both would run on the same data.
// Compose may have asked those to stop just now, and gone away since.
func (x *Engine) dropReplacements(ctx context.Context, rep *ops.Reporter, s store.Service) error {
	now := time.Now()
	replaced := func() (old, made []container.Summary, err error) {
		list, err := x.stackContainers(ctx, s)
		if err != nil {
			return nil, nil, err
		}
		by := map[string][]container.Summary{}
		for _, c := range list {
			if c.State == container.StateCreated {
				by[stackPlaceOf(c)] = append(by[stackPlaceOf(c)], c)
			}
		}
		for _, c := range list {
			if c.State != container.StateCreated && by[stackPlaceOf(c)] != nil {
				old, made = append(old, c), append(made, by[stackPlaceOf(c)]...)
			}
		}
		return old, made, nil
	}
	old, _, err := replaced()
	if err != nil {
		return err
	}
	for _, c := range old {
		if c.State != container.StateRunning {
			continue
		}
		if err := x.waitDown(ctx, c.ID, 10, func(_ context.Context, _ string, grace int) time.Time {
			return stopAsked{now, grace}.until()
		}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	_, made, err := replaced()
	if err != nil {
		return err
	}
	for _, c := range made {
		if _, err := x.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove %s: %w", containerName(c), err)
		}
		rep.Logf("removed %s, which was to replace a container that is still there", containerName(c))
	}
	return nil
}

// stackGoesBack puts back what ran before a deploy that failed. It returns
// the deploy's error with what became of the stack.
func (x *Engine) stackGoesBack(ctx context.Context, rep *ops.Reporter, s store.Service, c *stackCopy, writes []string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	e := x.main
	rep.Step("Go back")
	if err := x.dropReplacements(ctx, rep, s); err != nil {
		return fmt.Errorf("%w; the previous version could not be put back: %w", cause, err)
	}
	if c == nil {
		return cause
	}
	if err := x.runStackCopy(ctx, rep, s, c, writes); err != nil {
		return fmt.Errorf("%w; the previous version could not be put back: %w", cause, err)
	}
	if x.Remote() || x.meshActive(ctx) {
		_ = x.rememberStack(ctx, s)
	}
	if err := e.SyncRoutes(ctx); err != nil {
		rep.Logf("warning: proxy update failed: %v", err)
	}
	if s.Desired == "stopped" {
		return cause
	}
	rep.Logf("the previous version runs again")
	return cause
}

func (x *Engine) runStackCopy(ctx context.Context, rep *ops.Reporter, s store.Service, c *stackCopy, writes []string) error {
	e := x.main
	dir, file, err := e.composePaths(s)
	if err != nil {
		return err
	}
	if !s.Spec.Compose.Host {
		// The stack may have changed what its mounts lead to since.
		at := e.stackPlace(s, file)
		at.writes = writes
		risks, err := composeHostAccess(c.Checked, composeProject(s), at)
		if err != nil {
			return err
		}
		if len(risks) > 0 {
			return errors.New("it reaches the server itself now: " + strings.Join(risks, "; "))
		}
		if x.Remote() {
			if err := x.checkLinks(ctx, s, c.Checked); err != nil {
				return err
			}
		}
	}
	xctx, err := x.withCLI(ctx)
	if err != nil {
		return err
	}
	moved := map[string]bool{}
	var doc struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := json.Unmarshal(c.Config, &doc); err != nil {
		return err
	}
	for name, id := range c.Images {
		ref := doc.Services[name].Image
		if ref == "" {
			ref = composeProject(s) + "-" + name // as Compose names what it builds
		}
		if im, err := x.docker.ImageInspect(ctx, ref); err != nil || im.ID != id {
			moved[name] = true
		}
	}
	b, err := c.backConfig(moved)
	if err != nil {
		return err
	}
	back := filepath.Join(e.stackCopyDir(s.ID), "back.json")
	if err := writeNew(back, b); err != nil {
		return err
	}
	compose := func(args ...string) error {
		w := rep.Writer()
		defer w.Flush()
		return run(xctx, w, dir, cliEnvOf(xctx), "docker", slices.Concat([]string{"compose", "-p", composeProject(s), "-f", back, "--project-directory", dir}, args)...)
	}
	orphans := []string{}
	if e.Converting(ctx, s.ID) == nil {
		orphans = append(orphans, "--remove-orphans")
	}
	taken, err := e.takenNames(ctx, s)
	if err != nil {
		return err
	}
	if err := compose(append([]string{"create", "--no-build"}, orphans...)...); err != nil {
		return err
	}
	if err := x.dropNames(ctx, s, taken); err != nil {
		return err
	}
	c.Used = true
	if err := e.writeStackCopy(s.ID, *c); err != nil {
		return err
	}
	if s.Desired == "stopped" {
		return nil
	}
	return compose(append([]string{"up", "-d", "--no-build"}, orphans...)...)
}
