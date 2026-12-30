//go:build !windows

package oldname

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	oldLabel, newLabel = "dev.passify.", "dev.boatyard."
	aside              = "-before-boatyard" // follows the name of a container that was put away
	storageName        = "passify-storage"
	storageConf        = "/etc/garage.toml"
)

// The volumes and networks that carry the old name.
var (
	ownVolumes  = []string{"passify_caddy_data", "passify_postgres_data", "passify_storage_data", "passify_registry"}
	ownNetworks = []string{"passify", "passify-postgres", "passify-storage"}
	// spare is a volume that only holds what boatyard-server loads again. The
	// proxy would resume from it with folders that are gone.
	spare = "passify_caddy_config"
)

type mover struct {
	layout
	docker *client.Client
	log    *slog.Logger
	j      *journal
	// addrs maps the storage server's old address to its new one.
	addrs map[string]string
	// conf is the storage server's file of settings.
	conf     []byte
	confHead *tar.Header
	// failAt ends the move at a step, for tests.
	failAt string
}

func (m *mover) step(name string) error {
	m.log.Info("move", "step", name)
	if m.failAt == name || os.Getenv("BOATYARD_MOVE_FAIL") == name {
		return fmt.Errorf("asked to fail at %q", name)
	}
	if os.Getenv("BOATYARD_MOVE_KILL") == name { // a power cut, for tests
		_ = exec.Command("kill", "-9", fmt.Sprint(os.Getpid())).Run()
		select {}
	}
	return nil
}

func (m *mover) run(ctx context.Context) error {
	steps := []struct {
		name string
		do   func(context.Context) error
	}{
		{"check", m.check},
		{"images", m.tagImages},
		{"networks", m.makeNetworks},
		{"stop", m.putAway},
		{"volumes", m.moveVolumes},
		{"folders", m.moveFolders},
		{"database", m.moveDatabase},
		{"start", m.startNew},
	}
	for _, s := range steps {
		if err := m.step(s.name); err != nil {
			return err
		}
		if err := s.do(ctx); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	if err := m.step("finish"); err != nil {
		return err
	}
	m.j.Done = true
	return m.save(m.j)
}

// check refuses before anything is touched.
func (m *mover) check(ctx context.Context) error {
	if os.Getuid() != 0 {
		return errors.New("needs root")
	}
	if exists(m.p(newDir)) || exists(m.p(newEtc)) {
		return fmt.Errorf("%s or %s exists already", newDir, newEtc)
	}
	// What is mounted in there comes back at the next start of the machine
	// under the old path, from fstab.
	b, _ := os.ReadFile("/proc/self/mounts")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && strings.HasPrefix(f[1], m.p(oldDir)) {
			return fmt.Errorf("%s is mounted inside %s", f[1], oldDir)
		}
	}
	if _, err := m.docker.Ping(ctx, client.PingOptions{}); err != nil {
		return err
	}
	if n, err := countServers(ctx, m.p(oldDir)+"/data/passify.db"); err != nil {
		return err
	} else if n > 0 {
		return fmt.Errorf("%d more servers belong to this one, and only a single server can move", n)
	}
	list, err := m.ours(ctx, newLabel)
	if err != nil {
		return err
	}
	if len(list) > 0 {
		return fmt.Errorf("a container of Boatyard exists already: %s", list[0].Names[0])
	}
	if err := m.save(m.j); err != nil {
		return err
	}
	// From here on only the journal says how to go back. Otherwise systemd
	// puts the version from before in place after a crash, and that one knows
	// nothing of a move that was cut short.
	return gone(m.p(oldDir) + "/passifyd.pending")
}

// ours lists every container with a label of that prefix.
func (m *mover) ours(ctx context.Context, prefix string) ([]container.Summary, error) {
	res, err := m.docker.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(res.Items, func(c container.Summary) bool {
		for k := range c.Labels {
			if strings.HasPrefix(k, prefix) && k != prefix+"builder" { // that one is an image's
				return false
			}
		}
		return true
	}), nil
}

func (m *mover) tagImages(ctx context.Context) error {
	res, err := m.docker.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return err
	}
	for _, im := range res.Items {
		for _, t := range im.RepoTags {
			if n := Image(t); n != t {
				m.j.Images = append(m.j.Images, oldNew{t, n})
			}
		}
	}
	if err := m.save(m.j); err != nil {
		return err
	}
	for _, x := range m.j.Images {
		if _, err := m.docker.ImageTag(ctx, client.ImageTagOptions{Source: x.Old, Target: x.New}); err != nil {
			return fmt.Errorf("%s: %w", x.Old, err)
		}
	}
	return nil
}

func newName(s string) string { return "boatyard" + strings.TrimPrefix(s, "passify") }

func (m *mover) makeNetworks(ctx context.Context) error {
	m.addrs = map[string]string{}
	found := map[string]network.Inspect{}
	for _, name := range ownNetworks {
		in, err := m.docker.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if in.Network.Name != name {
			continue
		}
		found[name] = in.Network
		m.j.Networks = append(m.j.Networks, oldNew{name, newName(name)})
	}
	if err := m.save(m.j); err != nil {
		return err
	}
	for _, x := range m.j.Networks {
		old := found[x.Old]
		opts := client.NetworkCreateOptions{Driver: old.Driver, Attachable: old.Attachable, Internal: old.Internal,
			EnableIPv6: &old.EnableIPv6, Options: old.Options, Labels: labels(old.Labels)}
		if x.Old == storageName {
			ipam, err := m.storageRange(ctx, opts, old)
			if err != nil {
				return err
			}
			opts.IPAM = ipam
		}
		if _, err := m.docker.NetworkCreate(ctx, x.New, opts); err != nil {
			return fmt.Errorf("network %s: %w", x.New, err)
		}
	}
	return nil
}

// storageRange gives the storage server's network a free range as Boatyard
// lays it out: the server has the last address, the proxy one of the lower
// half.
func (m *mover) storageRange(ctx context.Context, opts client.NetworkCreateOptions, old network.Inspect) (*network.IPAM, error) {
	const probe = "boatyard-storage-probe"
	_, _ = m.docker.NetworkRemove(ctx, probe, client.NetworkRemoveOptions{})
	if _, err := m.docker.NetworkCreate(ctx, probe, opts); err != nil {
		return nil, err
	}
	in, err := m.docker.NetworkInspect(ctx, probe, client.NetworkInspectOptions{})
	_, _ = m.docker.NetworkRemove(ctx, probe, client.NetworkRemoveOptions{})
	if err != nil {
		return nil, err
	}
	last := func(cs []network.IPAMConfig) (network.IPAMConfig, string) {
		for _, c := range cs {
			if c.Subnet.Addr().Is4() && c.Subnet.Bits() <= 28 {
				a := c.Subnet.Masked().Addr().As4()
				n := binary.BigEndian.Uint32(a[:]) | (1<<(32-c.Subnet.Bits()) - 1)
				binary.BigEndian.PutUint32(a[:], n-1)
				return c, netip.AddrFrom4(a).String()
			}
		}
		return network.IPAMConfig{}, ""
	}
	_, was := last(old.IPAM.Config)
	c, is := last(in.Network.IPAM.Config)
	if was == "" || is == "" {
		return nil, errors.New("no IPv4 range for the storage server")
	}
	m.addrs[was] = is
	return &network.IPAM{Config: []network.IPAMConfig{{Subnet: c.Subnet, IPRange: netip.PrefixFrom(c.Subnet.Masked().Addr(), c.Subnet.Bits()+1)}}}, nil
}

func labels(l map[string]string) map[string]string {
	out := make(map[string]string, len(l))
	for k, v := range l {
		out[Text(k)] = Text(v)
	}
	return out
}

// putAway stops every container and gives it another name. The proxy goes
// first: visitors get no answer rather than errors.
func (m *mover) putAway(ctx context.Context) error {
	list, err := m.ours(ctx, oldLabel)
	if err != nil {
		return err
	}
	for _, c := range list {
		in, err := m.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		st := in.Container.State
		if st == nil {
			return fmt.Errorf("Docker doesn't say whether %s runs", in.Container.Name)
		}
		m.j.Containers = append(m.j.Containers, oldCtr{ID: c.ID, Name: strings.TrimPrefix(in.Container.Name, "/"),
			Running: st.Running || st.Restarting, Steady: st.Running && !st.Restarting,
			Healthy: st.Health != nil && st.Health.Status == container.Healthy, Started: st.StartedAt})
	}
	slices.SortStableFunc(m.j.Containers, func(a, b oldCtr) int { return cmp.Compare(a.Started, b.Started) })
	if err := m.save(m.j); err != nil {
		return err
	}
	stop := func(c oldCtr) error {
		if _, err := m.docker.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil {
			return fmt.Errorf("stop %s: %w", c.Name, err)
		}
		return nil
	}
	// Databases last, once nothing writes to them any more.
	for _, group := range [][]string{{"proxy", "tunnel"}, nil, {"database", "shared-postgres", "shared-storage", "bucket"}} {
		var wg sync.WaitGroup
		var mu sync.Mutex
		var errs []error
		for _, c := range m.j.Containers {
			i := slices.IndexFunc(list, func(s container.Summary) bool { return s.ID == c.ID })
			kind := list[i].Labels[oldLabel+"kind"]
			first := kind == "proxy" || kind == "tunnel"
			last := slices.Contains([]string{"database", "shared-postgres", "shared-storage", "bucket"}, kind)
			if !c.Running || group == nil && (first || last) || group != nil && !slices.Contains(group, kind) {
				continue
			}
			wg.Go(func() {
				if err := stop(c); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	for _, c := range m.j.Containers {
		if c.Name == storageName {
			if err := m.readConf(ctx, c.ID); err != nil {
				return fmt.Errorf("read the settings of %s: %w", c.Name, err)
			}
		}
		if _, err := m.docker.ContainerRename(ctx, c.ID, client.ContainerRenameOptions{NewName: c.Name + aside}); err != nil {
			return fmt.Errorf("rename %s: %w", c.Name, err)
		}
	}
	return nil
}

func (m *mover) moveVolumes(ctx context.Context) error {
	for _, name := range ownVolumes {
		if _, err := m.docker.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); cerrdefs.IsNotFound(err) {
			continue
		} else if err != nil {
			return err
		}
		m.j.Volumes = append(m.j.Volumes, oldNew{name, newName(name)})
	}
	if err := m.save(m.j); err != nil {
		return err
	}
	for _, x := range m.j.Volumes {
		old, err := m.docker.VolumeInspect(ctx, x.Old, client.VolumeInspectOptions{})
		if err != nil {
			return err
		}
		if old.Volume.Driver != "local" || len(old.Volume.Options) > 0 || filepath.Base(old.Volume.Mountpoint) != "_data" {
			return fmt.Errorf("the volume %s isn't a plain folder", x.Old)
		}
		v, err := m.docker.VolumeCreate(ctx, client.VolumeCreateOptions{Name: x.New, Driver: "local", Labels: labels(old.Volume.Labels)})
		if err != nil {
			return err
		}
		// The folder itself changes places, in one step: whichever volume has
		// it has all of it.
		if err := os.Remove(v.Volume.Mountpoint); err != nil {
			return err
		}
		if err := os.Rename(old.Volume.Mountpoint, v.Volume.Mountpoint); err != nil {
			return err
		}
	}
	return nil
}

func (m *mover) moveFolders(context.Context) error {
	// The new service first: it starts the program should the power go right
	// after the folder has moved. The old place points to the new one until
	// the end, so that the old service finds the program too.
	if err := m.writeUnits(); err != nil {
		return err
	}
	if err := os.Rename(m.p(oldDir), m.p(newDir)); err != nil {
		return err
	}
	if err := os.Symlink(filepath.Base(newDir), m.p(oldDir)); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(m.p(newDir))); err != nil {
		return err
	}
	dir := m.p(newDir)
	if err := link(dir+"/passifyd", dir+"/boatyard-server"); err != nil {
		return err
	}
	if exists(m.p(oldEtc)) {
		if err := os.CopyFS(m.p(newEtc), os.DirFS(m.p(oldEtc))); err != nil {
			return err
		}
		if err := os.Chmod(m.p(newEtc), 0o755); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(m.p(oldEtc) + "/passify.env")
	if err != nil {
		return err
	}
	_ = os.Remove(m.p(newEtc) + "/passify.env")
	if err := os.WriteFile(m.p(newEtc)+"/boatyard.env", []byte(EnvFile(string(b))), 0o600); err != nil {
		return err
	}
	return m.newFiles()
}

// link makes to the same file as from, which stays.
func link(from, to string) error {
	_ = os.Remove(to)
	return os.Link(from, to)
}

// EnvFile puts the new names in a file of settings.
func EnvFile(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		t := strings.TrimPrefix(l, "#")
		if rest, ok := strings.CutPrefix(t, "PASSIFY_"); ok {
			l = l[:len(l)-len(t)] + "BOATYARD_" + rest
		}
		if strings.HasPrefix(l, "#") {
			l = strings.NewReplacer("Passify", "Boatyard", "systemctl restart passify", "systemctl restart boatyard", "PASSIFY_", "BOATYARD_", "passifyd", "boatyard-server").Replace(l)
		}
		lines[i] = Text(l)
	}
	return strings.Join(lines, "\n")
}

// newFiles writes the files with old names in them next to the old ones,
// which stay in place until everything runs: files of services that are
// mounted into containers, and what Boatyard keeps for compose stacks.
func (m *mover) newFiles() error {
	return newFiles(m.p(newDir) + "/data")
}

func newFiles(data string) error {
	stacks, _ := filepath.Glob(data + "/compose/*/*")
	copies, _ := filepath.Glob(data + "/stacks/*/*.json") // what a stack goes back to
	stacks = append(stacks, copies...)
	for _, p := range stacks {
		if err := newFile(p, data); err != nil {
			return err
		}
	}
	return filepath.WalkDir(data+"/files", func(p string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		return newFile(p, data)
	})
}

// kept is where the old form of changed files is until the move is done.
func kept(data string) string { return data + "/before-boatyard" }

func newFile(p, data string) error {
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	to := p
	if rest, ok := strings.CutPrefix(filepath.Base(p), "passify."); ok && strings.HasPrefix(p, data+"/compose/") {
		to = filepath.Join(filepath.Dir(p), "boatyard."+rest)
	}
	s := string(b)
	if !bytes.Contains(b, []byte{0}) {
		s = Text(s)
	}
	if s == string(b) && to == p {
		return nil
	}
	rel, err := filepath.Rel(data, p)
	if err != nil {
		return err
	}
	save := filepath.Join(kept(data), rel)
	if err := os.MkdirAll(filepath.Dir(save), 0o700); err != nil {
		return err
	}
	if err := os.Link(p, save); err != nil {
		return err
	}
	// A new file, not a change of the one that is kept.
	tmp := to + ".new"
	if err := os.WriteFile(tmp, []byte(s), st.Mode().Perm()); err != nil {
		return err
	}
	if err := own(tmp, st); err != nil {
		return err
	}
	if err := os.Chmod(tmp, st.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	if to != p {
		return os.Remove(p)
	}
	return nil
}

func (m *mover) moveDatabase(ctx context.Context) error {
	data := m.p(newDir) + "/data"
	return moveDatabase(ctx, data+"/passify.db", data+"/boatyard.db", data+"/master.key")
}

// startNew makes every container again and starts those that ran, in the
// order they once started in.
func (m *mover) startNew(ctx context.Context) error {
	type made struct {
		id string
		oldCtr
		db bool
	}
	ids := map[string]string{} // old id → new
	var run []made
	var olds []container.InspectResponse
	upStacks := map[string]bool{}
	for _, c := range m.j.Containers {
		in, err := m.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if c.Running {
			upStacks[in.Container.Config.Labels["com.docker.compose.project"]] = true
		}
		olds = append(olds, in.Container)
	}
	// Containers that share another one's network come after it.
	order := make([]int, len(olds))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(shares(olds[a]), shares(olds[b])) })
	byIndex := map[int]made{}
	for _, i := range order {
		old, c := olds[i], m.j.Containers[i]
		l := old.Config.Labels
		kind, project := l[oldLabel+"kind"], l["com.docker.compose.project"]
		switch {
		case kind == "proxy" || kind == "tunnel" || kind == "registry" || l[oldLabel+"service"] == "" && kind != "shared-postgres" && kind != "shared-storage":
			continue // boatyard-server makes these itself, or they were for one time
		case project != "" && !c.Running && upStacks[project]:
			continue // it did its work when the stack was deployed
		}
		id, err := m.again(ctx, old, c.Name, ids)
		if err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
		ids[old.ID] = id
		if c.Running {
			byIndex[i] = made{id, c, kind == "database" || strings.HasPrefix(kind, "shared-") || kind == "bucket"}
		}
	}
	for _, i := range slices.Sorted(maps.Keys(byIndex)) {
		run = append(run, byIndex[i])
	}
	slices.SortStableFunc(run, func(a, b made) int {
		if a.db == b.db {
			return 0
		} else if a.db {
			return -1
		}
		return 1
	})
	start := func(x made) error {
		if _, err := m.docker.ContainerStart(ctx, x.id, client.ContainerStartOptions{}); err != nil {
			return fmt.Errorf("start %s: %w", x.Name, err)
		}
		return nil
	}
	i := 0
	for ; i < len(run) && run[i].db; i++ {
		if err := start(run[i]); err != nil {
			return err
		}
	}
	for _, x := range run[:i] {
		if err := m.up(ctx, x.id, x.oldCtr, 0); err != nil {
			return err
		}
	}
	for _, x := range run[i:] {
		if err := start(x); err != nil {
			return err
		}
	}
	for _, x := range run {
		if err := m.up(ctx, x.id, x.oldCtr, 5*time.Second); err != nil {
			return err
		}
	}
	return nil
}

// shares sorts containers that use another one's network, or volumes, last.
func shares(c container.InspectResponse) int {
	h := c.HostConfig
	if h.NetworkMode.IsContainer() || h.IpcMode.IsContainer() || h.PidMode.IsContainer() || len(h.VolumesFrom) > 0 {
		return 1
	}
	return 0
}

// again makes a container with the settings of old under the new names.
func (m *mover) again(ctx context.Context, old container.InspectResponse, name string, ids map[string]string) (string, error) {
	cfg, hc := *old.Config, *old.HostConfig
	if strings.HasPrefix(old.ID, cfg.Hostname) {
		cfg.Hostname = ""
	}
	cfg.Labels = labels(cfg.Labels)
	cfg.Env = slices.Clone(cfg.Env)
	for i := range cfg.Env {
		cfg.Env[i] = Text(cfg.Env[i])
	}
	cfg.Image = Image(cfg.Image)
	// The very image it runs, also when the name means another one by now.
	if img, err := m.docker.ImageInspect(ctx, cfg.Image); err != nil || img.ID != old.Image {
		cfg.Image = old.Image
	}

	volume := func(v string) string {
		if slices.Contains(ownVolumes, v) {
			return newName(v)
		}
		return v
	}
	hc.Binds = slices.Clone(hc.Binds)
	for i, b := range hc.Binds {
		src, rest, _ := strings.Cut(b, ":")
		hc.Binds[i] = Text(volume(src)+":") + rest
	}
	hc.Mounts = slices.Clone(hc.Mounts)
	have := map[string]bool{}
	for i, x := range hc.Mounts {
		if x.Type == mount.TypeVolume {
			hc.Mounts[i].Source = volume(x.Source)
		} else {
			hc.Mounts[i].Source = Text(x.Source)
		}
		have[x.Target] = x.Type != mount.TypeVolume || x.Source != ""
	}
	for _, b := range hc.Binds {
		if f := strings.Split(b, ":"); len(f) > 1 {
			have[f[1]] = true
		}
	}
	// Volumes without a name keep their content too.
	for _, x := range old.Mounts {
		if x.Type != mount.TypeVolume || x.Name == "" || have[x.Destination] || len(hc.VolumesFrom) > 0 {
			continue
		}
		hc.Mounts = slices.DeleteFunc(hc.Mounts, func(y mount.Mount) bool { return y.Target == x.Destination })
		hc.Mounts = append(hc.Mounts, mount.Mount{Type: mount.TypeVolume, Source: volume(x.Name), Target: x.Destination, ReadOnly: !x.RW})
	}

	other := func(mode string) string {
		if id, ok := strings.CutPrefix(mode, "container:"); ok && ids[id] != "" {
			return "container:" + ids[id]
		}
		return mode
	}
	netName := func(n string) string {
		if slices.Contains(ownNetworks, n) {
			return newName(n)
		}
		return n
	}
	hc.NetworkMode = container.NetworkMode(netName(other(string(hc.NetworkMode))))
	hc.IpcMode = container.IpcMode(other(string(hc.IpcMode)))
	hc.PidMode = container.PidMode(other(string(hc.PidMode)))
	hc.VolumesFrom = slices.Clone(hc.VolumesFrom)
	for i, v := range hc.VolumesFrom {
		id, mode, _ := strings.Cut(v, ":")
		if ids[id] != "" {
			hc.VolumesFrom[i] = strings.TrimSuffix(ids[id]+":"+mode, ":")
		}
	}

	nets := map[string]*network.EndpointSettings{}
	if old.NetworkSettings != nil && !hc.NetworkMode.IsContainer() && !hc.NetworkMode.IsHost() && !hc.NetworkMode.IsNone() {
		for n, ep := range old.NetworkSettings.Networks {
			x := &network.EndpointSettings{}
			if ep != nil {
				x.Links, x.DriverOpts, x.GwPriority = ep.Links, ep.DriverOpts, ep.GwPriority
				if c := ep.IPAMConfig; c != nil {
					y := *c
					if a := m.addrs[y.IPv4Address.String()]; a != "" && n == storageName {
						y.IPv4Address = netip.MustParseAddr(a)
					}
					x.IPAMConfig = &y
				}
				x.Aliases = slices.DeleteFunc(slices.Clone(ep.Aliases), func(a string) bool { return strings.HasPrefix(old.ID, a) })
			}
			nets[netName(n)] = x
		}
	}
	opts := client.ContainerCreateOptions{Name: Text(name), Config: &cfg, HostConfig: &hc}
	first := string(hc.NetworkMode)
	if nets[first] == nil && len(nets) > 0 {
		// Docker's default network isn't one of them, though that is what the
		// mode says when a container was made straight on another one.
		first = slices.Sorted(maps.Keys(nets))[0]
	}
	if nets[first] != nil {
		opts.NetworkingConfig = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{first: nets[first]}}
	}
	if hc.NetworkMode.IsContainer() {
		cfg.Hostname, cfg.Domainname, cfg.ExposedPorts = "", "", nil
	}
	res, err := m.docker.ContainerCreate(ctx, opts)
	if err != nil {
		return "", err
	}
	for _, n := range slices.Sorted(maps.Keys(nets)) {
		if n == first {
			continue
		}
		if _, err := m.docker.NetworkConnect(ctx, n, client.NetworkConnectOptions{Container: res.ID, EndpointConfig: nets[n]}); err != nil {
			return "", fmt.Errorf("connect to %s: %w", n, err)
		}
	}
	if name == storageName {
		if err := m.writeConf(ctx, res.ID); err != nil {
			return "", err
		}
	}
	return res.ID, nil
}

// readConf reads the file Boatyard put into the shared storage server. That
// needs the server's volume, so it comes before that one moves.
func (m *mover) readConf(ctx context.Context, from string) error {
	res, err := m.docker.CopyFromContainer(ctx, from, client.CopyFromContainerOptions{SourcePath: storageConf})
	if err != nil {
		return err
	}
	defer res.Content.Close()
	tr := tar.NewReader(res.Content)
	if m.confHead, err = tr.Next(); err != nil {
		return err
	}
	m.conf, err = io.ReadAll(tr)
	return err
}

// writeConf puts it into the new one, with its new address.
func (m *mover) writeConf(ctx context.Context, to string) error {
	if m.confHead == nil {
		return errors.New("its settings weren't read")
	}
	s := Text(string(m.conf))
	for was, is := range m.addrs {
		s = strings.ReplaceAll(s, `"`+was+`:`, `"`+is+`:`)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	h := *m.confHead
	h.Size, h.Name = int64(len(s)), filepath.Base(storageConf)
	if err := tw.WriteHeader(&h); err != nil {
		return err
	}
	if _, err := tw.Write([]byte(s)); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	_, err := m.docker.CopyToContainer(ctx, to, client.CopyToContainerOptions{DestinationPath: filepath.Dir(storageConf), Content: &buf})
	return err
}

// up waits until a container runs without starting over, and is healthy when
// it was before. An app may start over a few times until what it needs is
// there.
func (m *mover) up(ctx context.Context, id string, was oldCtr, steady time.Duration) error {
	if !was.Steady {
		return nil // it kept starting over before, too
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		in, err := m.docker.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		st := in.Container.State
		why := "it is " + string(st.Status)
		if st.Running && !st.Restarting {
			at, _ := time.Parse(time.RFC3339Nano, st.StartedAt)
			switch {
			case was.Healthy && st.Health != nil && st.Health.Status != container.Healthy:
				why = "it is " + string(st.Health.Status)
			case time.Since(at) >= steady:
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s didn't come up: %s", was.Name, why)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// undo goes back to how it was, from whichever step was reached. Every part
// can be done twice.
func (m *mover) undo(ctx context.Context) error {
	list, err := m.ours(ctx, newLabel)
	if err != nil {
		return err
	}
	for _, c := range list {
		if _, err := m.docker.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil {
			m.log.Warn("stop", "container", c.Names[0], "err", err)
		}
		if _, err := m.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	for _, x := range m.j.Volumes {
		old, err := m.docker.VolumeInspect(ctx, x.Old, client.VolumeInspectOptions{})
		if err != nil {
			return err
		}
		v, err := m.docker.VolumeInspect(ctx, x.New, client.VolumeInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		} else if err != nil {
			return err
		}
		if !exists(old.Volume.Mountpoint) {
			if err := os.Rename(v.Volume.Mountpoint, old.Volume.Mountpoint); err != nil {
				return err
			}
		}
		if _, err := m.docker.VolumeRemove(ctx, x.New, client.VolumeRemoveOptions{Force: true}); err != nil {
			return err
		}
	}
	if err := m.undoFolders(); err != nil {
		return err
	}
	// Had the version from before run in the meantime, it made its proxy anew.
	olds, err := m.ours(ctx, oldLabel)
	if err != nil {
		return err
	}
	for _, c := range olds {
		if slices.Contains([]string{"proxy", "tunnel", "registry"}, c.Labels[oldLabel+"kind"]) &&
			len(m.j.Containers) > 0 && !slices.ContainsFunc(m.j.Containers, func(o oldCtr) bool { return o.ID == c.ID }) {
			if _, err := m.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
				return err
			}
		}
	}
	for _, c := range m.j.Containers {
		in, err := m.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
		if strings.TrimPrefix(in.Container.Name, "/") != c.Name {
			if _, err := m.docker.ContainerRename(ctx, c.ID, client.ContainerRenameOptions{NewName: c.Name}); err != nil {
				return err
			}
		}
	}
	// One that doesn't start keeps none of the others down.
	for _, c := range m.j.Containers {
		if c.Running {
			if _, err := m.docker.ContainerStart(ctx, c.ID, client.ContainerStartOptions{}); err != nil {
				m.log.Error("start again", "container", c.Name, "err", err)
			}
		}
	}
	for _, x := range m.j.Networks {
		if _, err := m.docker.NetworkRemove(ctx, x.New, client.NetworkRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			m.log.Warn("remove network", "network", x.New, "err", err)
		}
	}
	for _, x := range m.j.Images {
		_, _ = m.docker.ImageRemove(ctx, x.New, client.ImageRemoveOptions{})
	}
	// The journal goes first: the version from before would leave it, for a
	// later move to take it for its own.
	if err := os.Remove(m.p(m.journal)); err != nil {
		return err
	}
	return m.previous()
}

func (m *mover) undoFolders() error {
	if err := m.dropPointer(); err != nil {
		return err
	}
	if exists(m.p(newDir)) && !exists(m.p(oldDir)) {
		data := m.p(newDir) + "/data"
		for _, sfx := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(data + "/boatyard.db" + sfx)
		}
		root := kept(data)
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			if to := filepath.Join(data, rel); strings.HasPrefix(filepath.Base(rel), "passify.") {
				_ = os.Remove(filepath.Join(filepath.Dir(to), "boatyard."+strings.TrimPrefix(filepath.Base(rel), "passify.")))
			}
			return os.Rename(p, filepath.Join(data, rel))
		})
		if err != nil {
			return err
		}
		_ = os.RemoveAll(root)
		_ = os.Remove(m.p(newDir) + "/boatyard-server")
		if err := os.Rename(m.p(newDir), m.p(oldDir)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(m.p(newEtc)); err != nil {
		return err
	}
	if exists(m.p(units + "boatyard.service")) {
		_ = m.system("disable", "boatyard.service")
	}
	return errors.Join(gone(m.p(units+"boatyard.service")), gone(m.p(units+"boatyard-rollback.service")))
}

func gone(p string) error { return os.RemoveAll(p) }

// dropPointer removes the link that the old folder has become.
func (m *mover) dropPointer() error {
	if st, err := os.Lstat(m.p(oldDir)); err != nil || st.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	return os.Remove(m.p(oldDir))
}

// previous puts the version from before the update back.
func (m *mover) previous() error {
	exe := m.p(oldDir) + "/passifyd"
	if !exists(exe + ".prev") {
		return nil
	}
	_ = os.Remove(exe + ".failed")
	if err := os.Rename(exe, exe+".failed"); err != nil {
		return err
	}
	if err := os.Rename(exe+".prev", exe); err != nil {
		return err
	}
	_ = os.Remove(exe + ".pending")
	return nil
}

func (m *mover) writeUnits() error {
	for _, sfx := range []string{".service", "-rollback.service"} {
		b, err := os.ReadFile(m.p(units + "passify" + sfx))
		if errors.Is(err, os.ErrNotExist) && sfx != ".service" {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(m.p(units+"boatyard"+sfx), []byte(Unit(string(b))), 0o644); err != nil {
			return err
		}
	}
	if err := m.system("daemon-reload"); err != nil {
		return err
	}
	return m.system("enable", "boatyard.service")
}

// Unit puts the new names in a systemd unit.
func Unit(s string) string {
	return strings.NewReplacer("passifyd", "boatyard-server", "passify", "boatyard", "Passify", "Boatyard").Replace(s)
}

// clean removes what is left of the old name. What doesn't work is only told:
// nothing depends on it.
func (m *mover) clean(ctx context.Context) {
	bad := func(what string, err error) {
		if err != nil && !cerrdefs.IsNotFound(err) {
			m.log.Warn("clean up after the move", "what", what, "err", err)
		}
	}
	for _, c := range m.j.Containers {
		_, err := m.docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true})
		bad(c.Name, err)
	}
	for _, x := range m.j.Volumes {
		// Only one whose folder has moved.
		if v, err := m.docker.VolumeInspect(ctx, x.Old, client.VolumeInspectOptions{}); err == nil && !exists(v.Volume.Mountpoint) {
			_, err := m.docker.VolumeRemove(ctx, x.Old, client.VolumeRemoveOptions{Force: true})
			bad(x.Old, err)
		}
	}
	_, err := m.docker.VolumeRemove(ctx, spare, client.VolumeRemoveOptions{Force: true})
	bad(spare, err)
	for _, x := range m.j.Networks {
		_, err := m.docker.NetworkRemove(ctx, x.Old, client.NetworkRemoveOptions{})
		bad(x.Old, err)
	}
	for _, x := range m.j.Images {
		_, err := m.docker.ImageRemove(ctx, x.Old, client.ImageRemoveOptions{})
		bad(x.Old, err)
	}
	dropRules(m.log)
	_ = exec.Command("ip", "link", "del", "passify0").Run()

	bad("folder", m.dropPointer())
	dir := m.p(newDir)
	for _, sfx := range []string{"", ".prev", ".failed", ".pending", ".new"} {
		// The version from before can't run on what has moved.
		bad("program", gone(dir+"/passifyd"+sfx))
	}
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		bad("database", gone(dir+"/data/passify.db"+sfx))
	}
	bad("database", gone(dir+"/data/passify.db"))
	bad("files", gone(kept(dir+"/data")))
	bad("settings", gone(m.p(oldEtc)))
	if exists(m.p(units + "passify.service")) {
		bad("service", m.system("disable", "passify.service"))
	}
	bad("service", gone(m.p(units+"passify.service")))
	bad("service", gone(m.p(units+"passify-rollback.service")))
	bad("journal", gone(m.p(m.journal)))
}

// dropRules removes the firewall rules and chains of the old name.
func dropRules(log *slog.Logger) {
	for _, bin := range []string{"iptables", "ip6tables"} {
		for _, table := range []string{"filter", "nat"} {
			out, err := exec.Command(bin, "-t", table, "-S").Output()
			if err != nil {
				continue
			}
			var chains []string
			for _, l := range strings.Split(string(out), "\n") {
				if n, ok := strings.CutPrefix(l, "-N PASSIFY-"); ok {
					chains = append(chains, "PASSIFY-"+n)
				}
				if rule, ok := strings.CutPrefix(l, "-A "); ok && !strings.HasPrefix(rule, "PASSIFY-") && (strings.Contains(l, " -j PASSIFY-") || strings.Contains(l, `"passify mesh"`)) {
					args := strings.Fields(strings.ReplaceAll(rule, `"passify mesh"`, "passify\x00mesh"))
					for i := range args {
						args[i] = strings.ReplaceAll(args[i], "\x00", " ")
					}
					if err := exec.Command(bin, append([]string{"-t", table, "-D"}, args...)...).Run(); err != nil {
						log.Warn("clean up after the move", "what", l, "err", err)
					}
				}
			}
			for _, c := range chains {
				_ = exec.Command(bin, "-t", table, "-F", c).Run()
			}
			for _, c := range chains {
				_ = exec.Command(bin, "-t", table, "-X", c).Run()
			}
		}
	}
}
