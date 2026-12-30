package engine

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// Volume backups stream a gzipped tar of a named volume out of a throwaway
// container that mounts it read-only; restores stream one back in. A copy
// of a volume a running program writes to may catch it mid-write: databases
// are backed up with pg_dump instead, and restores need the service stopped.

const volumeHelperImage = "alpine:3"

// VolumeName is the Docker volume behind a service's named volume.
func VolumeName(serviceID, name string) string { return volumeName(serviceID, name) }

// ServiceVolumes maps the named volumes of a service that can be backed up
// to their Docker volumes: an app's named volumes, and every volume a
// compose stack made. Postgres services have none here: their databases
// are dumped instead, since a copy of a running server's files may not start.
func (e *Engine) ServiceVolumes(ctx context.Context, s store.Service) (map[string]string, error) {
	out := map[string]string{}
	if s.Spec == nil {
		return out, nil
	}
	switch s.Spec.Kind {
	case spec.KindDatabase:
		// SQL databases are dumped instead; Redis keeps its data volume.
		if s.Spec.Database == nil || s.Spec.Database.HasDatabases() {
			return out, nil
		}
		out["data"] = volumeName(s.ID, s.Spec.Database.DataVolume())
		if i := s.Spec.DataVolume(); i >= 0 {
			if v := dockerVolume(s.ID, s.Spec.Volumes[i]); v != "" {
				out["data"] = v
			}
		}
		return out, nil
	case spec.KindCompose:
		x, err := e.at(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		res, err := x.docker.VolumeList(ctx, client.VolumeListOptions{
			Filters: make(client.Filters).Add("label", "com.docker.compose.project="+composeProject(s)),
		})
		if err != nil {
			return nil, err
		}
		for _, v := range res.Items {
			name := v.Labels["com.docker.compose.volume"]
			if name == "" {
				name = v.Name
			}
			out[name] = v.Name
		}
		return out, nil
	}
	for _, v := range s.Spec.Volumes {
		if v.External != "" {
			out[v.External] = v.External
		} else if v.Name != "" {
			out[v.Name] = volumeName(s.ID, v.Name)
		}
	}
	return out, nil
}

func (e *Engine) volumeHelper(ctx context.Context) error {
	if e.imageExists(ctx, volumeHelperImage) {
		return nil
	}
	return e.pull(ctx, volumeHelperImage, io.Discard)
}

// ServiceFolders maps the folders that a compose stack writes to beside its
// file ("./data") to where they are on its server. They can be backed up
// like volumes: wherever a Docker volume is asked for, such a path does.
func (e *Engine) ServiceFolders(ctx context.Context, s store.Service) (map[string]string, error) {
	out := map[string]string{}
	if s.Spec == nil || s.Spec.Kind != spec.KindCompose || s.Spec.Compose == nil {
		return out, nil
	}
	x, err := e.at(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	list, err := x.stackContainers(ctx, s)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(x.composeRoot(s))
	if err != nil {
		return nil, err
	}
	dir, _, err := x.composePaths(s)
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	var found []string
	for _, c := range list {
		for _, m := range c.Mounts {
			if m.Type != mount.TypeBind || !m.RW || !within(root, m.Source) || slices.Contains(found, m.Source) {
				continue
			}
			// What isn't a folder came with the stack's files, which the main
			// server has, also for a stack that runs on another one.
			if fi, err := os.Lstat(m.Source); err == nil && !fi.IsDir() {
				continue
			}
			found = append(found, m.Source)
		}
	}
	for _, f := range found {
		if slices.ContainsFunc(found, func(o string) bool { return o != f && within(o, f) }) {
			continue // it is in another one
		}
		rel, err := filepath.Rel(dir, f)
		if err != nil {
			continue
		}
		name := filepath.ToSlash(rel)
		if name != "." && !strings.HasPrefix(name, "../") {
			name = "./" + name
		}
		out[name] = f
	}
	return out, nil
}

// inVolume runs a script in a throwaway container that has a service's
// volume, or a folder of its stack, at /v. The folder is reached from inside
// the container, so a link that the stack put in its way leads nowhere.
func (x *Engine) inVolume(ctx context.Context, vol string, write bool, stdin io.Reader, stdout io.Writer, script string, args ...string) error {
	name := "boatyard-volume-" + suffix()
	// Docker would write all that comes out into the container's log too.
	run := []string{"run", "--rm", "--name", name, "--log-driver", "none", "--network", "none"}
	if stdin != nil {
		run = append(run, "-i")
	}
	ro := ":ro"
	if write {
		ro = ""
	}
	if !filepath.IsAbs(vol) {
		run = append(run, "-v", vol+":/v"+ro)
	} else {
		root, rel, err := x.stackFolder(vol)
		if err != nil {
			return err
		}
		run = append(run, "-v", root+":/s"+ro, "-e", "PFY_AT=/s/"+rel)
		first := `[ -d "$PFY_AT/." ] || { echo "the folder isn't there" >&2; exit 1; }; `
		if write {
			first = `mkdir -p "$PFY_AT"; `
		}
		script = first + `ln -s "$PFY_AT" /v; ` + script
	}
	err := runDocker(ctx, stdin, stdout, append(append(run, volumeHelperImage, "sh", "-c", script, "sh"), args...)...)
	if err != nil {
		// Only the command line ended: the container may go on reading.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = runDocker(cctx, nil, io.Discard, "rm", "-f", name)
	}
	return err
}

// stackFolder splits the path of a folder of a stack into the stack's own
// folder and the way from there.
func (x *Engine) stackFolder(path string) (root, rel string, err error) {
	all, err := filepath.Abs(filepath.Join(x.cfg.DataDir, "compose"))
	if err != nil {
		return "", "", err
	}
	in, err := filepath.Rel(all, path)
	id, rel, ok := strings.Cut(in, string(filepath.Separator))
	if err != nil || !ok || id == ".." || id == "." {
		return "", "", fmt.Errorf("%s is not in a stack's folder", path)
	}
	return filepath.Join(all, id), rel, nil
}

// onVolume points the Docker command line at the server a service runs on,
// which is where its volumes are, with the helper image there. A volume's
// name alone never tells: another server may have one of the same name.
func (e *Engine) onVolume(ctx context.Context, serviceID, vol string) (context.Context, error) {
	x, ctx, err := e.atCLI(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	if filepath.IsAbs(vol) {
		return ctx, x.volumeHelper(ctx)
	}
	// Docker would create a missing one, empty.
	if err := runDocker(ctx, nil, io.Discard, "volume", "inspect", vol); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such volume") {
			return nil, fmt.Errorf("%w: %s", errNoVolume, vol)
		}
		return nil, err
	}
	return ctx, x.volumeHelper(ctx)
}

var errNoVolume = errors.New("the volume doesn't exist on the service's server")

// DumpVolume writes a tar.gz of a service's Docker volume to w.
func (e *Engine) DumpVolume(ctx context.Context, serviceID, vol string, w io.Writer) error {
	ctx, err := e.onVolume(ctx, serviceID, vol)
	if err != nil {
		return err
	}
	return e.inVolume(ctx, vol, false, nil, w, "exec tar -C /v -czf - .")
}

// RestoreVolume replaces the contents of a service's Docker volume with a
// tar.gz, which open opens: once to read it to the end, so that a broken or
// too big one empties nothing, and again to unpack it. Nothing may be using
// the volume.
func (e *Engine) RestoreVolume(ctx context.Context, serviceID, vol string, open func() (io.ReadCloser, error)) error {
	rc, err := open()
	if err != nil {
		return err
	}
	need, err := unpackedSize(rc)
	rc.Close()
	if err != nil {
		return untouched(err)
	}
	ctx, err = e.onVolume(ctx, serviceID, vol)
	if err != nil {
		return untouched(err)
	}
	if err := volumeFree(ctx, vol); err != nil {
		return untouched(err)
	}
	if err := e.inVolume(ctx, vol, true, nil, io.Discard, volumeRoom, strconv.FormatInt(need>>10, 10)); err != nil {
		return untouched(err)
	}
	if rc, err = open(); err != nil {
		return err
	}
	defer rc.Close()
	return e.inVolume(ctx, vol, true, rc, io.Discard, "cd /v && find . -mindepth 1 -delete && exec tar -C /v -xzf -")
}

// ErrUntouched marks a restore that failed before it changed anything.
var ErrUntouched = errors.New("what is there was left as it is")

func untouched(err error) error { return fmt.Errorf("%w; %w", err, ErrUntouched) }

// volumeRoom fails when $1 KiB don't fit in the volume once it is empty.
const volumeRoom = `free=$(df -Pk /v/. | awk 'NR==2 {print $4}'); used=$(du -sk /v/. | cut -f1)
[ -n "$free" ] && [ -n "$used" ] || exit 0
[ "$1" -le $((free + used)) ] || { echo "not enough free disk space: the backup unpacks to $(($1 / 1024)) MiB, and there is room for $(((free + used) / 1024)) MiB" >&2; exit 1; }`

// unpackedSize reads a tar.gz to its end and returns about how much disk it
// takes unpacked. An archive without any file must not empty a volume.
func unpackedSize(r io.Reader) (int64, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, fmt.Errorf("read the backup: %w", err)
	}
	const block = 4 << 10
	var n int64
	files := false
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err == nil {
			_, err = io.Copy(io.Discard, tr)
		}
		if err != nil {
			return 0, fmt.Errorf("read the backup: %w", err)
		}
		files = files || path.Clean(h.Name) != "."
		switch h.Typeflag {
		case tar.TypeReg:
			n += (h.Size + block - 1) / block * block
		case tar.TypeDir:
			n += block
		}
	}
	if !files {
		return 0, errors.New("this backup holds no files")
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return 0, fmt.Errorf("read the backup: %w", err)
	}
	return n, nil
}

// volumeFree refuses when a running container uses the volume.
func volumeFree(ctx context.Context, vol string) error {
	var users strings.Builder
	if err := runDocker(ctx, nil, &users, "ps", "-q", "--filter", "volume="+vol); err != nil {
		return err
	}
	if strings.TrimSpace(users.String()) != "" {
		return errors.New("stop the service first: its containers still use the volume")
	}
	return nil
}

func runDocker(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	defer dockerChanged()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = cliEnvOf(ctx)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("docker %s: %s", args[0], msg)
	}
	return nil
}
