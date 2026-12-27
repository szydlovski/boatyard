package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealth(t *testing.T) {
	status := 200
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		w.WriteHeader(status)
	})
	plain, secure := httptest.NewServer(h), httptest.NewTLSServer(h)
	defer plain.Close()
	defer secure.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(plain.URL, "http://"), ":")

	for _, listen := range []string{"127.0.0.1:" + port, "0.0.0.0:" + port, "[::]:" + port, ":" + port} {
		t.Setenv("BRIDGE_LISTEN", listen)
		if err := health(t.Context()); err != nil {
			t.Errorf("%s: %v", listen, err)
		}
	}
	status = 500
	if err := health(t.Context()); err == nil {
		t.Error("a Bridge that answers 500 isn't healthy")
	}
	status = 200
	t.Setenv("BRIDGE_LISTEN", strings.TrimPrefix(secure.URL, "https://"))
	if err := health(t.Context()); err == nil {
		t.Error("plain http to an https port must fail")
	}
	t.Setenv("BRIDGE_TLS_CERT", "cert.pem")
	if err := health(t.Context()); err != nil {
		t.Errorf("https: %v", err)
	}
}
