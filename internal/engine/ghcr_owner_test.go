package engine

import (
	"context"
	"testing"
)

// TestGHCROwnerScoping: the install's GitHub token is a confused deputy if a
// stack file can borrow it to pull another owner's private ghcr image. When
// a deploy is pinned to a repository owner, the token is handed out only for
// that owner; an explicit ghcr login is unaffected.
func TestGHCROwnerScoping(t *testing.T) {
	e, _ := testEngine(t, Config{
		GitHubTokens: func(_ context.Context, owner string) string {
			if owner == "" {
				return ""
			}
			return "tok-for-" + owner // the install reaches every owner
		},
	})
	ctx := context.Background()

	// A panel/CLI deploy (no restriction) may use the token for any owner.
	if _, p, ok := e.registryAuth(ctx, "ghcr.io/acme/api:1"); !ok || p != "tok-for-acme" {
		t.Errorf("unrestricted ghcr pull: %q %v", p, ok)
	}

	// A deploy pinned to owner "acme" may pull acme's images...
	own := withGHCROwner(ctx, "acme")
	if _, p, ok := e.registryAuth(own, "ghcr.io/acme/api:1"); !ok || p != "tok-for-acme" {
		t.Errorf("same-owner ghcr pull was blocked: %q %v", p, ok)
	}
	// ...but must not get a token for another owner's private image.
	if _, _, ok := e.registryAuth(own, "ghcr.io/victim/secret:1"); ok {
		t.Error("a pinned deploy borrowed the install token for another owner's image")
	}
	// Case folding: GitHub owners are case-insensitive.
	if _, _, ok := e.registryAuth(withGHCROwner(ctx, "Acme"), "ghcr.io/acme/api:1"); !ok {
		t.Error("owner comparison should ignore case")
	}

	// repoOwner understands the shapes a stack link stores.
	for in, want := range map[string]string{
		"acme/api":                        "acme",
		"https://github.com/acme/api.git": "acme",
		"git@github.com:acme/api.git":     "acme",
		"upload:abc123":                   "",
		"":                                "",
	} {
		if got := repoOwner(in); got != want {
			t.Errorf("repoOwner(%q)=%q want %q", in, got, want)
		}
	}
}
