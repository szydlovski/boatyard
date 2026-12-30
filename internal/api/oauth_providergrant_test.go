package api

import (
	"context"
	"testing"
	"time"

	"boatyard/internal/store"
)

// TestProviderGrantsEndWithProviderAccess: an app (or CLI token) approved by a
// provider sign-in must stop working when that person's provider access ends,
// not keep the API for the grant's whole lifetime. endProviderSessions (run on
// provider removed / group rules changed) and "sign out everywhere" drop every
// grant whose approving session signed in with the provider; a grant approved
// with the API token is left alone.
func TestProviderGrantsEndWithProviderAccess(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()

	mkGrant := func(method string) string {
		c, err := s.st.CreateOAuthClient(ctx, store.OAuthClient{Name: "app-" + method})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		access := "acc_" + randomString(24)
		g, err := s.st.CreateOAuthGrant(ctx, store.OAuthGrant{
			ClientID: c.ID, Who: "kamil@example.com", Method: method, Role: store.RoleAdmin,
			Audience: "api", TokenFP: s.tokenFP(), CreatedAt: now, LastUsed: now,
			AccessExpires: now.Add(time.Hour), ExpiresAt: now.Add(30 * 24 * time.Hour),
		}, hashSecret(access), hashSecret("ref_"+randomString(24)))
		if err != nil {
			t.Fatal(err)
		}
		_ = g
		return access
	}
	alive := func(access string) bool {
		_, err := s.st.GrantByAccess(ctx, hashSecret(access), time.Now())
		return err == nil
	}

	oidcTok := mkGrant("oidc")
	apiTok := mkGrant("token")
	if !alive(oidcTok) || !alive(apiTok) {
		t.Fatal("a freshly created grant was not found")
	}

	s.endProviderSessions(ctx, "groups changed")
	if alive(oidcTok) {
		t.Error("an app approved by a provider sign-in outlived the end of provider access")
	}
	if !alive(apiTok) {
		t.Error("an app approved with the API token was disconnected along with the provider's")
	}
}
