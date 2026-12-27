package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// health asks the Bridge that runs on this machine with the same settings
// whether it answers.
func health(ctx context.Context) error {
	host, port, err := net.SplitHostPort(env("BRIDGE_LISTEN", defaultListen))
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	scheme := "http"
	if os.Getenv("BRIDGE_TLS_CERT") != "" {
		scheme = "https"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", scheme+"://"+net.JoinHostPort(host, port)+"/api/v1/health", nil)
	if err != nil {
		return err
	}
	// No proxy, and its certificate names the public address, not this one.
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("it answered HTTP %d", res.StatusCode)
	}
	return nil
}
