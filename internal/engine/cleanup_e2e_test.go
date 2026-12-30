package engine

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// A service ran five versions of a downloaded image. The cleanup keeps the
// one that runs and two before it, leaves what others brought and what no
// registry has, and says what it freed; the disk view agrees with it.
func TestE2ECleanupDownloadedImages(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	image(t, RegistryImage)
	image(t, volumeHelperImage)
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %s", strings.Join(args, " "), out)
		}
		return strings.TrimSpace(string(out))
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := l.Addr().String()
	l.Close()
	ctr := "cleanup-" + suffix()
	names := []string{}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-fv", ctr+"-reg", ctr, ctr+"-tmp").Run()
		_ = exec.Command("docker", append([]string{"rmi", "-f"}, names...)...).Run()
		_ = exec.Command("docker", "volume", "rm", ctr).Run()
	})
	docker("run", "-d", "--name", ctr+"-reg", "-p", reg+":5000", RegistryImage)
	for i := 0; ; i++ {
		if code, err := httpGet(ctx, "http://"+reg+"/v2/"); err == nil && code == 200 {
			break
		} else if i == 100 {
			t.Fatal("the registry didn't start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	const mb = 1 << 20
	made := func(name string, push bool) string {
		t.Helper()
		ref := reg + "/" + name
		names = append(names, ref)
		// Not built, or its layers would stay as build cache.
		tmp := ctr + "-tmp"
		docker("run", "--name", tmp, volumeHelperImage, "sh", "-c", "head -c 5242880 /dev/urandom > /big")
		docker("commit", tmp, ref)
		docker("rm", tmp)
		if push {
			docker("push", "-q", ref)
			docker("rmi", ref)
		}
		return ref
	}
	var web []string
	for v := 1; v <= 5; v++ {
		web = append(web, made(fmt.Sprintf("web:%d", v), true))
	}
	foreign, byHand := made("foreign:1", true), made("hand:1", false)
	docker("pull", "-q", foreign)
	for _, ref := range web {
		var log strings.Builder
		if err := e.pull(ctx, ref, &log); err != nil {
			t.Fatal(err)
		}
	}
	e.noteImages(ctx, "", byHand) // a deploy of an image only this server has
	e.editNoted(ctx, func(all []notedImage) []notedImage {
		for i := range all {
			all[i].At = all[i].At.Add(-48 * time.Hour)
		}
		return all
	})
	p, err := e.st.CreateProject(ctx, "cleanup")
	if err != nil {
		t.Fatal(err)
	}
	envs, _ := e.st.Environments(ctx, p.ID)
	s := deployed(t, e.st, envs[0].ID, "web", web...)
	docker("run", "-d", "--name", ctr, "--label", LabelService+"="+s.ID, "-v", ctr+":/data", web[4],
		"sh", "-c", "head -c 3145728 /dev/urandom > /data/x; head -c 2097152 /dev/urandom > /y; sleep 600")
	time.Sleep(time.Second)

	u, err := e.DiskUse(ctx, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]string{}
	for _, im := range u.Images.Items {
		for _, n := range im.Names {
			state[n] = im.State
		}
		if slices.Contains(im.Names, web[0]) && (im.Bytes < 5*mb || im.Bytes > 12*mb) {
			t.Errorf("%s: %d bytes of its own", web[0], im.Bytes)
		}
	}
	for ref, want := range map[string]string{web[0]: ImageRemovable, web[1]: ImageRemovable, web[2]: ImageKept, web[3]: ImageKept, web[4]: ImageUsed, foreign: ImageOther, byHand: ImageOther} {
		if state[ref] != want {
			t.Errorf("%s is %q, want %s", ref, state[ref], want)
		}
	}
	vol, box := DiskVolume{}, DiskContainer{}
	for _, v := range u.Volumes.Items {
		if v.Name == ctr {
			vol = v
		}
	}
	for _, c := range u.Containers.Items {
		if c.Name == ctr {
			box = c
		}
	}
	if vol.Bytes < 3*mb || !slices.Equal(vol.UsedBy, []string{"cleanup.production.web"}) {
		t.Errorf("volume: %+v", vol)
	}
	if box.Bytes < 2*mb || box.Service != "cleanup.production.web" {
		t.Errorf("container: %+v", box)
	}
	if u.Used == 0 || u.Total <= u.Used || u.BuildCache.Limit != cacheLimit(u.Total) || u.Removable < 10*mb || u.Other <= 0 {
		t.Errorf("disk: %+v", u)
	}

	rep, err := e.PruneImages(ctx, 2)
	if err != nil || len(rep.Errors) > 0 {
		t.Fatal(err, rep.Errors)
	}
	for _, r := range web[:2] {
		if !slices.Contains(rep.ImagesRemoved, r) || e.imageExists(ctx, r) {
			t.Errorf("%s stayed: %v", r, rep.ImagesRemoved)
		}
	}
	for _, r := range append([]string{foreign, byHand, volumeHelperImage}, web[2:]...) {
		if !e.imageExists(ctx, r) {
			t.Errorf("%s is gone", r)
		}
	}
	// Each of the two had 5 MB of its own, twice: packed and unpacked.
	if rep.SpaceReclaimed < 10*mb || rep.SpaceReclaimed > 60*mb {
		t.Errorf("says it freed %d", rep.SpaceReclaimed)
	}
	// An image the cleanup took comes back.
	if err := e.pull(ctx, web[0], &strings.Builder{}); err != nil {
		t.Error(err)
	}
}

// Builds of the last week can fill a disk by themselves: the longest unused
// go until the limit is met.
func TestE2EBuildCacheLimit(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	image(t, volumeHelperImage)
	mark := suffix()
	build := func(n int) {
		t.Helper()
		cmd := exec.Command("docker", "build", "-q", "--output", "type=cacheonly", "-")
		cmd.Stdin = strings.NewReader(fmt.Sprintf("FROM %s\nRUN echo %s-%d; head -c 8388608 /dev/urandom > /big\n", volumeHelperImage, mark, n))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %s", out)
		}
	}
	for n := range 5 {
		build(n)
	}
	was, err := e.dockerUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const mb = 1 << 20
	if was.cacheBytes < 40*mb {
		t.Fatalf("five builds left %d bytes", was.cacheBytes)
	}
	if err := e.trimCache(ctx, nil, was.cacheBytes+mb); err != nil {
		t.Fatal(err)
	}
	if u, _ := e.dockerUse(ctx); u.cacheBytes != was.cacheBytes {
		t.Errorf("under the limit, but went from %d to %d", was.cacheBytes, u.cacheBytes)
	}
	if err := e.trimCache(ctx, nil, 20*mb); err != nil {
		t.Fatal(err)
	}
	u, err := e.dockerUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if u.cacheBytes > 20*mb || u.cacheBytes < 8*mb {
		t.Errorf("%d bytes left of %d, limit %d", u.cacheBytes, was.cacheBytes, 20*mb)
	}
	left := ""
	for _, c := range u.cache {
		left += c.Description + "\n"
	}
	if !strings.Contains(left, mark+"-4;") || strings.Contains(left, mark+"-0;") {
		t.Errorf("the newest should stay and the oldest go:\n%s", left)
	}
}

// Build cache of layers that images have too takes space of its own (Docker's
// containerd image store), so the limit covers it. And the cleanup frees at
// least what the disk view promises, also when old cache can't go because
// newer cache builds on it.
func TestE2EBuildCacheOfImages(t *testing.T) {
	e := dockerEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if !e.canMerge(ctx) {
		t.Skip("the older image store keeps one copy")
	}
	image(t, volumeHelperImage)
	const mb = 1 << 20
	mark := suffix()
	tag := func(n int) string { return fmt.Sprintf("boatyard/cache-production-%s:%d", mark, n) }
	t.Cleanup(func() {
		for n := range 5 {
			_ = exec.Command("docker", "rmi", "-f", tag(n)).Run()
		}
	})
	for n := range 5 {
		cmd := exec.Command("docker", "build", "-q", "-t", tag(n), "-")
		cmd.Stdin = strings.NewReader(fmt.Sprintf("FROM %s\nRUN echo %s; head -c 8388608 /dev/urandom > /deps\nRUN echo %d; head -c 16777216 /dev/urandom > /big\n", volumeHelperImage, mark, n))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %s", out)
		}
	}
	mine := func(u dockerUse) (n int) {
		for _, c := range u.cache {
			if c.Shared && strings.Contains(c.Description, "head -c 16777216") {
				n++
			}
		}
		return n
	}
	was, err := e.dockerUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if mine(was) != 5 || was.cacheBytes < 5*16*mb {
		t.Fatalf("%d records, %d bytes of cache", mine(was), was.cacheBytes)
	}
	used, _, ok := e.diskSpace(ctx)
	if err := e.trimCache(ctx, nil, 90*mb); err != nil {
		t.Fatal(err)
	}
	u, err := e.dockerUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := mine(u); n != 2 || u.cacheBytes > 90*mb {
		t.Errorf("%d of 5 records left, %d bytes", n, u.cacheBytes)
	}
	// Three copies of 16 MB, less what others write to this disk meanwhile.
	if now, _, ok2 := e.diskSpace(ctx); !ok || !ok2 || int64(used)-int64(now) < 3*14*mb {
		t.Errorf("the disk went from %d to %d", used, now)
	}
	for n := range 5 { // the images don't need it
		if out, err := exec.Command("docker", "run", "--rm", tag(n), "wc", "-c", "/big").CombinedOutput(); err != nil || !strings.HasPrefix(string(out), "16777216") {
			t.Errorf("image %d: %s", n, out)
		}
	}

	// No service has these images, so they go, and their cache with them.
	d, err := e.DiskUse(ctx, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := e.PruneImages(ctx, 2)
	if err != nil || len(rep.Errors) > 0 {
		t.Fatal(err, rep.Errors)
	}
	t.Logf("promised %d MB, freed %d MB", d.Removable/mb, rep.SpaceReclaimed/mb)
	if d.Removable < 5*2*16*mb || rep.SpaceReclaimed < uint64(d.Removable)*9/10 {
		t.Errorf("promised %d, freed %d", d.Removable, rep.SpaceReclaimed)
	}
	if u, _ := e.dockerUse(ctx); strings.Contains(fmt.Sprint(u.cache), mark) {
		t.Error("cache of the removed images stayed")
	}
	if d, err = e.DiskUse(ctx, "", 2); err != nil || d.Removable > 2*mb {
		t.Errorf("right after a cleanup there is %d to clean up: %v", d.Removable, err)
	}
}
