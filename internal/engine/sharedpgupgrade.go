package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// Upgrading the shared Postgres server to a new major version. It works like
// the upgrade of a dedicated database (dbupgrade.go): everything is copied
// into a new volume and compared while no app can write, and then a container
// of the new version takes the place of the old one (sharedpgswap.go). All
// shared databases are away meanwhile.
//
// The old volume stays for a week and can be gone back to. What is going on
// is written down first, and mendSharedPG brings it to an end from anywhere:
// before everything is copied by starting the old server again, afterwards
// with whichever container works.

// sharedPGUpgradeKey is the setting with the unfinished upgrade.
const sharedPGUpgradeKey = "sharedPostgres.upgrade"

// SharedPGUpgradeSteps are the steps of an upgrade, for its operation;
// SharedPGBackSteps those of going back to an old copy.
var (
	SharedPGUpgradeSteps = []string{"Check", "Stop", "Copy", "Compare", "Switch over", "Finish"}
	SharedPGBackSteps    = []string{"Check", "Stop", "Switch over", "Finish"}
)

// sharedPGMove takes the server from one volume to another.
type sharedPGMove struct {
	From        string `json:"from"` // volume
	FromVersion string `json:"fromVersion"`
	To          string `json:"to"` // volume
	ToVersion   string `json:"toVersion"`
	// Copied: the new volume is complete, and its container may have been
	// started. It is never thrown away from here on.
	Copied bool `json:"copied,omitempty"`
	// Kept: no upgrade but a return to this old copy, which To is.
	Kept string `json:"kept,omitempty"`
}

func (e *Engine) sharedPGUpgrade(ctx context.Context) (sharedPGMove, bool) {
	var u sharedPGMove
	b, err := e.main.st.Setting(ctx, sharedPGUpgradeKey)
	if err != nil || json.Unmarshal(b, &u) != nil || u.To == "" {
		return sharedPGMove{}, false
	}
	return u, true
}

func (e *Engine) saveSharedPGUpgrade(ctx context.Context, u sharedPGMove) error {
	b, _ := json.Marshal(u)
	return e.st.SetSetting(ctx, sharedPGUpgradeKey, b)
}

func (e *Engine) forgetSharedPGUpgrade(ctx context.Context) error {
	return e.st.SetSetting(ctx, sharedPGUpgradeKey, []byte("{}"))
}

// SharedPGNewer is the version the shared server can be upgraded to, "" when
// it has it or doesn't run.
func (e *Engine) SharedPGNewer(ctx context.Context) string {
	v, exists, err := e.sharedPGVersion(ctx)
	if err != nil || !exists || spec.CompareSeries(pgSeries(v), pgSeries(spec.SharedPostgresVersion)) >= 0 {
		return ""
	}
	return spec.SharedPostgresVersion
}

// SharedPGAway estimates how long an upgrade keeps the shared databases away.
// It goes by a small server with a slow disk, where 9 databases of 307 MB took
// 2 min 35 s: too long is a better surprise than too short.
func SharedPGAway(databases int, size int64) time.Duration {
	const start, each, perSecond = 15 * time.Second, 2 * time.Second, 2_400_000
	return start + time.Duration(databases)*each + time.Duration(size/perSecond)*time.Second
}

// aboutMinutes is an estimate in words, rounded up.
func aboutMinutes(d time.Duration) string {
	switch m := int((d + time.Minute - 1) / time.Minute); {
	case m <= 1:
		return "up to a minute"
	case m < 90:
		return fmt.Sprintf("about %d minutes", m)
	default:
		return fmt.Sprintf("about %d hours", (m+59)/60)
	}
}

// SharedPGCopies are the old copies of the shared server's data.
func (e *Engine) SharedPGCopies(ctx context.Context) []Kept { return e.KeptCopies(ctx, SharedPGMeshID) }

// sharedPGAt reads what the running server is and holds the data in.
func (e *Engine) sharedPGAt(ctx context.Context) (in container.InspectResponse, version, volume string, err error) {
	res, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return in, "", "", errors.New("there is no shared Postgres server yet")
	} else if err != nil {
		return in, "", "", err
	}
	in = res.Container
	if in.State == nil || !in.State.Running || in.Config == nil || in.HostConfig == nil || in.NetworkSettings == nil {
		return in, "", "", errors.New("the shared Postgres server doesn't run: start one of its databases first")
	}
	if version, _, err = e.sharedPGVersion(ctx); err != nil {
		return in, "", "", err
	}
	volume = dataVolumeOf(in)
	if volume == "" {
		return in, "", "", errors.New("can't tell which volume the shared Postgres server keeps its data in")
	}
	return in, version, volume, nil
}

// dataVolumeOf is the named volume the shared server's container has its data
// in. Postgres 18's image adds a nameless one.
func dataVolumeOf(in container.InspectResponse) string {
	for _, m := range in.Mounts {
		if m.Type == "volume" && strings.HasPrefix(m.Name, sharedPGVolume) {
			return m.Name
		}
	}
	return ""
}

// UpgradeSharedPG moves the shared server to the version new ones get.
func (e *Engine) UpgradeSharedPG(ctx context.Context, rep *ops.Reporter) (err error) {
	e = e.main
	sharedPGMu.Lock()
	defer sharedPGMu.Unlock()
	if err := e.mendSharedPG(ctx, rep); err != nil {
		return err
	}
	rep.Step("Check")
	in, version, volume, err := e.sharedPGAt(ctx)
	if err != nil {
		return err
	}
	to := spec.SharedPostgresVersion
	if spec.CompareSeries(pgSeries(version), pgSeries(to)) >= 0 {
		return fmt.Errorf("the shared Postgres server is on %s already", pgSeries(version))
	}
	rep.Logf("Postgres %s to %s", version, to)
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		return err
	}
	image := "postgres:" + to
	w := rep.Writer()
	perr := e.pull(ctx, image, w)
	w.Flush()
	if perr != nil {
		if !e.imageExists(ctx, image) {
			return perr
		}
		rep.Logf("pull failed, using the local copy: %v", perr)
	}
	u := sharedPGMove{From: volume, FromVersion: version, To: sharedPGVolume + "_" + pgSeries(to) + "_" + suffix(), ToVersion: to}
	if err := e.saveSharedPGUpgrade(ctx, u); err != nil {
		return err
	}
	defer e.endSharedPGMove(ctx, rep, &err)
	if err := e.checkSpace(ctx, rep, SharedPGName, "", u.To); err != nil {
		return err
	}
	admin := func(v string) *spec.DB {
		return &spec.DB{Engine: spec.EnginePostgres, Version: v, User: sharedPGAdmin, Password: pw, Database: "postgres"}
	}
	fresh, err := e.startSharedPGAlone(ctx, "new", to, u.To, pw, "")
	if err != nil {
		return fmt.Errorf("start %s: %w", image, err)
	}
	src, dst := dbEnd{e, SharedPGName, admin(version)}, dbEnd{e, fresh, admin(to)}
	if err := missingInTarget(ctx, src, dst); err != nil {
		return err
	}
	left, err := notCopied(ctx, src)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		rep.Logf("not copied, set it up again afterwards: %s", strings.Join(left, "; "))
	}

	st := e.SharedPostgres(ctx) // before the lock, which it waits for itself
	// Backups and restores that are under way would be cut off.
	if !sharedPGUse.TryLock() {
		return ErrSharedPGBusy
	}
	locked := true
	unlock := func() {
		if locked {
			locked = false
			sharedPGUse.Unlock()
		}
	}
	defer unlock()
	rep.Step("Stop")
	rep.Logf("all shared databases are away from now until the new version starts, %s by the size of the data; apps that use them report errors until then", aboutMinutes(SharedPGAway(st.Databases, st.SizeBytes)))
	began := time.Now()
	if err := e.stop(ctx, rep, SharedPGName, sharedPGGrace); err != nil {
		return err
	}
	rep.Step("Copy")
	if src.ctr, err = e.startSharedPGAlone(ctx, "old", version, volume, pw, in.Image); err != nil {
		return fmt.Errorf("start the old version without its network: %w", err)
	}
	if err := copyDatabases(ctx, rep, src, dst); err != nil {
		return err
	}
	if _, err := dst.lines(ctx, pgEnv(dst.d, "template1"), sharedPGClose, pgQuery); err != nil {
		return err
	}
	for _, c := range []string{src.ctr, fresh} {
		// A clean stop, so the new version finds its files in order.
		if err := e.stop(ctx, rep, c, 120); err != nil {
			return err
		}
		res, err := e.docker.ContainerInspect(ctx, c, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if c == fresh && res.Container.State.ExitCode != 0 {
			return fmt.Errorf("the new version didn't stop cleanly (exit code %d)", res.Container.State.ExitCode)
		}
	}
	if err := e.removeUpgradeContainers(ctx, SharedPGMeshID); err != nil {
		return err
	}
	u.Copied = true
	if err := e.saveSharedPGUpgrade(ctx, u); err != nil {
		return err
	}
	if err := e.switchSharedPG(ctx, rep, u, pw); err != nil {
		return err
	}
	rep.Logf("the shared databases were away for %s", time.Since(began).Round(time.Second))
	rep.Logf("the old data stays until %s; go back to it or delete it under Settings", time.Now().Add(KeepFor).Format("2 January"))
	unlock()
	rep.Step("Finish")
	if err := refreshStatistics(context.WithoutCancel(ctx), dbEnd{e, SharedPGName, admin(to)}); err != nil {
		rep.Logf("could not update the statistics, queries may be slow for a while: %v", err)
	}
	return nil
}

// SharedPGBack runs the shared server on an old copy of its data again. The
// data it leaves is kept in turn.
func (e *Engine) SharedPGBack(ctx context.Context, rep *ops.Reporter, keptID string) (err error) {
	e = e.main
	sharedPGMu.Lock()
	defer sharedPGMu.Unlock()
	if err := e.mendSharedPG(ctx, rep); err != nil {
		return err
	}
	rep.Step("Check")
	k, err := e.keptCopy(ctx, SharedPGMeshID, keptID)
	if err != nil {
		return err
	}
	_, version, volume, err := e.sharedPGAt(ctx)
	if err != nil {
		return err
	}
	if len(k.Volumes) != 1 || k.Version == "" || k.Volumes[0] == volume {
		return ErrNoKept
	}
	if _, err := e.docker.VolumeInspect(ctx, k.Volumes[0], client.VolumeInspectOptions{}); err != nil {
		return fmt.Errorf("the old copy: %w", err)
	}
	pw, err := e.sharedAdminPassword(ctx)
	if err != nil {
		return err
	}
	image := "postgres:" + k.Version
	if !e.imageExists(ctx, image) {
		w := rep.Writer()
		err := e.pull(ctx, image, w)
		w.Flush()
		if err != nil {
			return err
		}
	}
	if !sharedPGUse.TryLock() {
		return ErrSharedPGBusy
	}
	locked := true
	defer func() {
		if locked {
			sharedPGUse.Unlock()
		}
	}()
	u := sharedPGMove{From: volume, FromVersion: version, To: k.Volumes[0], ToVersion: k.Version, Copied: true, Kept: k.ID}
	if err := e.saveSharedPGUpgrade(ctx, u); err != nil {
		return err
	}
	defer e.endSharedPGMove(ctx, rep, &err)
	rep.Step("Stop")
	if err := e.stop(ctx, rep, SharedPGName, sharedPGGrace); err != nil {
		return err
	}
	if err := e.switchSharedPG(ctx, rep, u, pw); err != nil {
		return err
	}
	locked = false
	sharedPGUse.Unlock()
	rep.Step("Finish")
	if err := e.sharedPGSorting(context.WithoutCancel(ctx), rep); err != nil {
		rep.Logf("warning: %v", err)
	}
	return e.sharedPGLogins(context.WithoutCancel(ctx), rep)
}

// sharedPGLogins brings the logins of an old copy in step with the services
// of today: passwords, connection caps, which are stopped, and databases
// made since.
func (e *Engine) sharedPGLogins(ctx context.Context, rep *ops.Reporter) error {
	svcs, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return err
	}
	var failed []error
	for _, s := range svcs {
		if s.Kind != spec.KindDatabase || s.DeployedRevision == 0 {
			continue
		}
		sp, err := e.st.Spec(ctx, s.ID, s.DeployedRevision)
		if err != nil || !sp.IsShared() {
			continue
		}
		d := sp.Database
		out, err := e.sharedSQL(ctx, `SELECT 'there' FROM pg_database WHERE datname = :'d';`, map[string]string{"d": d.Database})
		if err == nil && !strings.Contains(out, "there") {
			rep.Logf("%s isn't in the old copy: it is empty now", d.Database)
		}
		if err == nil {
			err = e.sharedPGEnsure(ctx, d)
		}
		if err == nil && s.Desired == "stopped" {
			err = e.sharedLogin(ctx, d, false)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", d.Database, err))
		}
	}
	return errors.Join(failed...)
}

// endSharedPGMove puts the old server back when an upgrade failed.
func (e *Engine) endSharedPGMove(ctx context.Context, rep *ops.Reporter, failed *error) {
	if *failed == nil {
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	if _, ok := e.sharedPGUpgrade(bg); !ok {
		return // settled on the way
	}
	if err := e.mendSharedPG(bg, rep); err != nil {
		rep.Logf("could not put the old version back yet (%v); Boatyard tries again", err)
	}
}

// startSharedPGAlone runs a version on a volume with no network at all, and
// waits until it answers. With image, the exact one of the old server, it is
// only read from.
func (e *Engine) startSharedPGAlone(ctx context.Context, role, version, volume, pw, image string) (string, error) {
	cfg, hc := e.sharedPGConfig(version, volume, pw)
	cfg.Labels = map[string]string{LabelManaged: "true", LabelUpgrade: SharedPGMeshID}
	if image != "" {
		cfg.Image = image
		cfg.Cmd = append(cfg.Cmd, "-c", "default_transaction_read_only=on")
	}
	hc.NetworkMode = "none"
	hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
	name := SharedPGName + "-upgrade-" + role
	res, err := e.create(ctx, client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: hc})
	if err != nil {
		return "", err
	}
	if _, err := e.docker.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return "", err
	}
	return name, e.waitDatabase(ctx, name, 15*time.Minute)
}

// switchSharedPG puts a container on the new volume in place of the stopped
// one, which it falls back to.
func (e *Engine) switchSharedPG(ctx context.Context, rep *ops.Reporter, u sharedPGMove, pw string) error {
	res, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	old := res.Container
	cfg, fresh := e.sharedPGConfig(u.ToVersion, u.To, pw)
	// Limits someone gave the container by hand stay.
	hc := *old.HostConfig
	hc.Binds, hc.Mounts, hc.LogConfig = nil, fresh.Mounts, fresh.LogConfig
	return e.swapSharedPG(ctx, rep, old, *cfg, hc)
}

// mendSharedPGUpgrade brings an upgrade to an end. The caller holds
// sharedPGMu.
func (e *Engine) mendSharedPGUpgrade(ctx context.Context, rep *ops.Reporter, u sharedPGMove) error {
	if err := e.removeUpgradeContainers(ctx, SharedPGMeshID); err != nil {
		return err
	}
	if !u.Copied {
		// Nothing ever used the copy, and it may be what fills the disk.
		if err := e.removeVolume(ctx, u.To); err != nil {
			rep.Logf("could not delete the unfinished copy %s: %v", u.To, err)
		}
	}
	failed := e.mendSwap(ctx, rep, func() error { return e.sharedPGMoved(ctx, u) })
	if _, ok := e.sharedPGUpgrade(ctx); !ok {
		return failed
	}
	in, err := e.docker.ContainerInspect(ctx, SharedPGName, client.ContainerInspectOptions{})
	if err != nil && !cerrdefs.IsNotFound(err) {
		return errors.Join(failed, err)
	}
	if err == nil {
		if !in.Container.State.Running {
			rep.Logf("starting the shared Postgres server again")
			if err := e.startSettled(ctx, SharedPGName, sharedPGGrace); err != nil {
				return errors.Join(failed, err)
			}
			if err := e.waitHealthy(ctx, rep, SharedPGName, &spec.Service{Kind: spec.KindDatabase}); err != nil {
				return errors.Join(failed, err)
			}
		}
		if dataVolumeOf(in.Container) == u.To {
			return errors.Join(failed, e.sharedPGMoved(ctx, u))
		}
	}
	// The old version serves again.
	if u.Copied && u.Kept == "" {
		// Apps may have reached the new one for a moment.
		if err := e.keepSharedPG(ctx, u.To, u.ToVersion, " (unfinished upgrade)"); err != nil {
			return errors.Join(failed, err)
		}
	}
	rep.Logf("the shared Postgres server is on %s as before", pgSeries(u.FromVersion))
	return errors.Join(failed, e.forgetSharedPGUpgrade(ctx))
}

// sharedPGMoved writes down that the server is on its new volume.
func (e *Engine) sharedPGMoved(ctx context.Context, u sharedPGMove) error {
	if err := e.st.SetSetting(ctx, sharedPGVolumeKey, []byte(u.To)); err != nil {
		return err
	}
	if err := e.st.SetSetting(ctx, sharedPGVersionKey, []byte(u.ToVersion)); err != nil {
		return err
	}
	if err := e.keepSharedPG(ctx, u.From, u.FromVersion, ""); err != nil {
		return err
	}
	if u.Kept != "" {
		if err := e.forgetKept(ctx, u.Kept); err != nil {
			return err
		}
	}
	return e.forgetSharedPGUpgrade(ctx)
}

func (e *Engine) keepSharedPG(ctx context.Context, volume, version, note string) error {
	return e.keep(ctx, Kept{ServiceID: SharedPGMeshID, Service: "Shared Postgres", Kind: "upgrade",
		Label: "Postgres " + strings.TrimSuffix(version, "-alpine") + note, Version: version, Volumes: []string{volume}})
}
