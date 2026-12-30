package report

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Paths Bridge serves to instances.
const (
	JoinPath   = "/api/v1/join"
	ReportPath = "/api/v1/report"
	LeavePath  = "/api/v1/leave"
)

// ErrRemoved: Bridge no longer knows this instance.
var ErrRemoved = errors.New("Boatyard Bridge has removed this instance")

// CodeRemoved is the error code that says so. A bare 401 could come from
// something in front of Bridge.
const CodeRemoved = "unknown_instance"

const codePrefix = "pfb_"

// Code is a join code: where Bridge is, and a secret that works once.
type Code struct {
	URL    string `json:"u"`
	Secret string `json:"s"`
}

func (c Code) String() string {
	b, _ := json.Marshal(c)
	return codePrefix + base64.RawURLEncoding.EncodeToString(b)
}

// ParseCode reads a join code as someone pasted it.
func ParseCode(s string) (Code, error) {
	var c Code
	bad := errors.New("that isn't a join code: copy the whole code from Add instance in Boatyard Bridge; it starts with " + codePrefix)
	s, ok := strings.CutPrefix(strings.Join(strings.Fields(s), ""), codePrefix)
	if !ok {
		return c, bad
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Secret == "" {
		return c, bad
	}
	c.URL, err = CheckURL(c.URL)
	return c, err
}

// CheckURL returns the origin of a Bridge address.
func CheckURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("%q is not the address of a Boatyard Bridge", Cut(s, 100))
	}
	return u.Scheme + "://" + u.Host, nil
}

var errPlain = errors.New("Boatyard Bridge must be reached over https: plain http is only allowed on a private network")

// private reports whether an address belongs to this machine or a private
// network (including the ranges VPNs such as Tailscale use).
func private(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}

func client() *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	plain := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil || !private(ap.Addr()) {
			return errPlain
		}
		return nil
	}}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 1, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}
	direct := &http.Transport{DialContext: plain.DialContext, MaxIdleConnsPerHost: 1, IdleConnTimeout: 90 * time.Second}
	return &http.Client{Timeout: 20 * time.Second, Transport: byScheme{https: tr, http: direct},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// byScheme never sends plain http through a proxy: it couldn't tell where
// it goes.
type byScheme struct{ https, http http.RoundTripper }

func (t byScheme) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme == "https" {
		return t.https.RoundTrip(r)
	}
	return t.http.RoundTrip(r)
}

var shared = client()

// call posts in to Bridge and reads its answer into out.
func call(ctx context.Context, base, path, token, version string, in, out any) error {
	var body bytes.Buffer
	z := gzip.NewWriter(&body)
	if err := json.NewEncoder(z).Encode(in); err != nil {
		return err
	}
	_ = z.Close() // to a buffer
	req, err := http.NewRequestWithContext(ctx, "POST", base+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("User-Agent", "Boatyard/"+version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := shared.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return err
	}
	if res.StatusCode == 200 {
		if err := json.Unmarshal(b, out); err != nil {
			return errors.New("something else than Boatyard Bridge answers there")
		}
		return nil
	}
	var e struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(b, &e)
	switch {
	case e.Error.Code == CodeRemoved:
		return ErrRemoved
	case e.Error.Message != "":
		return errors.New(Cut(e.Error.Message, maxText))
	case res.StatusCode/100 == 3:
		return fmt.Errorf("it sends visitors on to another address (HTTP %d)", res.StatusCode)
	}
	return fmt.Errorf("it answered HTTP %d", res.StatusCode)
}

// Hello introduces an instance that joins.
type Hello struct {
	Secret  string `json:"secret"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Panel   string `json:"panel,omitempty"`
}

// Welcome is what a joining instance gets.
type Welcome struct {
	Instance string `json:"instance"` // its ID on Bridge
	Token    string `json:"token"`    // lets it report, and nothing else
}

// Join trades a join code for a token.
func Join(ctx context.Context, c Code, h Hello) (Welcome, error) {
	h.Secret = c.Secret
	var w Welcome
	if err := call(ctx, c.URL, JoinPath, "", h.Version, h, &w); err != nil {
		return w, err
	}
	if w.Token == "" {
		return w, errors.New("something else than Boatyard Bridge answers there")
	}
	return w, nil
}
