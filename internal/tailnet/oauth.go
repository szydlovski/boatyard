package tailnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	// apiURL is Tailscale's API; tests have their own.
	apiURL = "https://api.tailscale.com"
	// apiWait is how long it may take to answer.
	apiWait = time.Minute
)

// deviceKey is the auth key that signs a device in: key itself, or one made
// with it when it is an OAuth client secret. tsnet would do the same, but
// nothing could end it while Tailscale's API takes the request and never
// answers.
func deviceKey(ctx context.Context, key string, tags []string) (string, error) {
	if !strings.HasPrefix(key, "tskey-client-") {
		return key, nil
	}
	ctx, cancel := context.WithTimeout(ctx, apiWait)
	defer cancel()
	var token struct {
		AccessToken string `json:"access_token"`
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"boatyard"}, "client_secret": {key}} // it goes by the secret alone
	if err := askAPI(ctx, "/api/v2/oauth/token", "application/x-www-form-urlencoded", "", []byte(form.Encode()), &token); err != nil {
		return "", fmt.Errorf("oauth2: %w", err)
	}
	if token.AccessToken == "" {
		return "", errors.New("oauth2: Tailscale sent no access token")
	}
	// By default such devices would vanish when they go offline.
	body, err := json.Marshal(map[string]any{"capabilities": map[string]any{"devices": map[string]any{"create": map[string]any{
		"reusable": false, "ephemeral": false, "preauthorized": true, "tags": tags,
	}}}})
	if err != nil {
		return "", err
	}
	var made struct {
		Key string `json:"key"`
	}
	if err := askAPI(ctx, "/api/v2/tailnet/-/keys", "application/json", token.AccessToken, body, &made); err != nil {
		return "", fmt.Errorf("make an auth key: %w", err)
	}
	if made.Key == "" {
		return "", errors.New("make an auth key: Tailscale sent none")
	}
	return made.Key, nil
}

func askAPI(ctx context.Context, path, kind, bearer string, body []byte, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", kind)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return noAnswer(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return noAnswer(err)
	}
	if resp.StatusCode != http.StatusOK {
		var said struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &said)
		return fmt.Errorf("%s %s", resp.Status, said.Message)
	}
	return json.Unmarshal(b, into)
}

func noAnswer(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errNoAnswer
	}
	return err
}

var errNoAnswer = errors.New("Tailscale's API doesn't answer")
