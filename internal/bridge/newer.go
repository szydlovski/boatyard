package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"passify/internal/changelog"
)

// tagPrefix is how Bridge's releases are told from Passify's.
const tagPrefix = "bridge-v"

// CheckNewer looks once a day whether a newer Bridge is out. Development
// builds don't ask.
func (b *Bridge) CheckNewer(ctx context.Context, repo, version string) {
	if _, ok := changelog.Number(version); !ok {
		return
	}
	for {
		v, err := newest(ctx, "https://api.github.com/repos/"+repo)
		wait := 24 * time.Hour
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			b.log.Warn("look for a newer Bridge", "err", err)
			wait = time.Hour
		default:
			if !changelog.Newer(v, version) {
				v = ""
			}
			b.mu.Lock()
			b.newer = v
			b.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// newest is the highest released version of Bridge, "" for none.
func newest(ctx context.Context, api string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", api+"/git/matching-refs/tags/"+tagPrefix, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "passify-bridge")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("GitHub answered HTTP %d", res.StatusCode)
	}
	var refs []struct {
		Ref string `json:"ref"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&refs); err != nil {
		return "", err
	}
	best := ""
	for _, r := range refs {
		v := strings.TrimPrefix(r.Ref, "refs/tags/"+tagPrefix)
		if _, ok := changelog.Number(v); ok && !strings.Contains(v, "-") && (best == "" || changelog.Newer(v, best)) {
			best = v
		}
	}
	return best, nil
}
