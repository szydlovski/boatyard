// Package httpx is what the web servers of Boatyard and Boatyard Bridge share:
// who is connecting, how often they may guess, and serving a built panel.
package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// NewLimiter returns one that has seen nobody yet.
func NewLimiter() *Limiter { return &Limiter{fails: map[string]*failState{}} }

// Limiter slows down whoever keeps failing to sign in.
type Limiter struct {
	mu    sync.Mutex
	fails map[string]*failState
}

type failState struct {
	n     int
	until time.Time
	last  time.Time
}

// Wait says how long an address must wait before its next attempt.
func (l *Limiter) Wait(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.fails[ip]; f != nil {
		return time.Until(f.until)
	}
	return 0
}

// Take is Wait for an attempt that starts now: it counts as failed until
// Record says otherwise, so many at once don't slip through together.
func (l *Limiter) Take(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.fails[key]; f != nil {
		if d := time.Until(f.until); d > 0 {
			return d
		}
	}
	l.note(key, false)
	return 0
}

// Record notes how an attempt went.
func (l *Limiter) Record(ip string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.note(ip, ok)
}

func (l *Limiter) note(ip string, ok bool) {
	if ok {
		delete(l.fails, ip)
		return
	}
	now := time.Now()
	if len(l.fails) > 10000 {
		// Someone is spraying addresses: forget the quiet ones.
		for k, f := range l.fails {
			if now.Sub(f.last) > 15*time.Minute {
				delete(l.fails, k)
			}
		}
	}
	f := l.fails[ip]
	if f == nil {
		f = &failState{}
		l.fails[ip] = f
	}
	f.n++
	f.last = now
	// Free tries for typos, then a growing pause up to a minute.
	if f.n >= 5 {
		d := time.Duration(1<<min(f.n-5, 6)) * time.Second
		f.until = now.Add(d)
	}
}

// Proxies says which peers, besides loopback, may set X-Forwarded-For and
// X-Forwarded-Proto; nil: none.
type Proxies func(netip.Addr) bool

// PeerAddr is the other end of the connection.
func PeerAddr(r *http.Request) (netip.Addr, string) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, host
	}
	return ip.Unmap(), ip.Unmap().String()
}

// Trusted reports whether a peer may set X-Forwarded-* headers.
func (p Proxies) Trusted(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	return p != nil && p(ip)
}

// ClientIP is the address of whoever is on the other end: the peer, or,
// when the peer is a trusted proxy, the nearest untrusted address in
// X-Forwarded-For (read right to left, since each proxy appends).
func (p Proxies) ClientIP(r *http.Request) string {
	ip, raw := PeerAddr(r)
	if !p.Trusted(ip) {
		return raw
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hops = append(hops, h)
			}
		}
	}
	client := raw
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(hops[i])
		if err != nil {
			break // garbage: stop at the last address we could vouch for
		}
		client = hop.Unmap().String()
		if !p.Trusted(hop.Unmap()) {
			break
		}
	}
	return client
}

// IsHTTPS reports whether the browser's connection used TLS: directly, or
// as a trusted proxy says.
func (p Proxies) IsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	ip, _ := PeerAddr(r)
	return p.Trusted(ip) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// GuessKey is who wrong passwords count for: an address, or the /64
// network of an IPv6 one, which a single customer usually has whole.
func GuessKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, _ := a.WithZone("").Prefix(64)
	return p.String()
}

// SameOrigin refuses cookie-authenticated requests sent by another site.
// SameSite=Strict already stops browsers from sending the cookie; this is
// the second lock.
func SameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}
