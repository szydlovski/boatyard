package api

import (
	"context"
	"testing"
	"time"

	"boatyard/internal/store"
)

// TestStillSignedTracksAppGrant: a long-lived stream (terminal, events)
// re-checks the sign-in behind it through stillSigned. For an app or CLI
// grant that means the stream ends when the grant is disconnected, not when
// its token would have expired.
func TestStillSignedTracksAppGrant(t *testing.T) {
	s := testServer(t)
	ctx := context.Background()
	c, err := s.st.CreateOAuthClient(ctx, store.OAuthClient{Name: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	g, err := s.st.CreateOAuthGrant(ctx, store.OAuthGrant{
		ClientID: c.ID, Who: "kamil@example.com", Role: store.RoleAdmin, Audience: "api",
		TokenFP: s.tokenFP(), CreatedAt: now, LastUsed: now,
		AccessExpires: now.Add(time.Hour), ExpiresAt: now.Add(30 * 24 * time.Hour),
	}, hashSecret("acc_"+randomString(24)), hashSecret("ref_"+randomString(24)))
	if err != nil {
		t.Fatal(err)
	}

	signer := "app." + g.ID
	if !s.stillSigned(ctx, signer) {
		t.Fatal("a live grant was treated as revoked")
	}
	if err := s.st.DeleteOAuthGrant(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if s.stillSigned(ctx, signer) {
		t.Error("a stream kept running after its grant was disconnected")
	}
	if s.stillSigned(ctx, "app.grt_nope") {
		t.Error("an unknown grant counted as signed in")
	}
}
