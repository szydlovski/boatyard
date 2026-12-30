package stack

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestOverlayForeignRepoRefused checks that a stack file can only build a
// service from the repository the file itself comes from. Pointing git.repo
// at another repository is refused, so whoever can push the file cannot have
// Boatyard clone a repository they have no access to. Regression for the
// GitHub-App cross-repository read finding.
func TestOverlayForeignRepoRefused(t *testing.T) {
	src := Source{Repo: "acme/web", Branch: "main"}

	// A different repository in git.repo is refused.
	foreign := json.RawMessage(`{"kind":"app","git":{"repo":"acme/secret-infra","branch":"main"},"build":{"start":"./x"}}`)
	if _, _, err := Overlay(nil, foreign, src, nil); err == nil {
		t.Fatal("a stack service pointing git.repo at another repository was allowed")
	} else if !strings.Contains(err.Error(), "own repository") {
		t.Fatalf("unexpected error %q", err)
	}

	// A cross-owner repository is refused too.
	cross := json.RawMessage(`{"kind":"app","git":{"repo":"https://github.com/other-org/private.git"},"build":{"start":"./x"}}`)
	if _, _, err := Overlay(nil, cross, src, nil); err == nil {
		t.Fatal("a cross-owner git.repo was allowed")
	}

	// The same repository (any spelling) is fine.
	same := json.RawMessage(`{"kind":"app","git":{"repo":"https://github.com/acme/web.git","branch":"dev"},"build":{"start":"./x"}}`)
	if _, _, err := Overlay(nil, same, src, nil); err != nil {
		t.Fatalf("same repository refused: %v", err)
	}

	// No git.repo (it defaults to the stack's own repository) is fine.
	def := json.RawMessage(`{"kind":"app","build":{"start":"./x"}}`)
	if sp, _, err := Overlay(nil, def, src, nil); err != nil {
		t.Fatalf("default repository refused: %v", err)
	} else if sp.Git == nil || sp.Git.Repo != "acme/web" {
		t.Fatalf("default repo not set to the source: %+v", sp.Git)
	}

	// An uploaded stack (no clone, no token) may name a git repo freely.
	up := Source{Repo: "upload:abc123"}
	if _, _, err := Overlay(nil, foreign, up, nil); err != nil {
		t.Fatalf("upload-sourced stack wrongly constrained: %v", err)
	}
}
