// boatyard-bridge is Boatyard Bridge: one place that oversees several Boatyard
// instances. It runs apart from them, so that it is there when one isn't.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"boatyard/internal/bridge"
	"boatyard/internal/bridge/self"
	"boatyard/internal/secret"
	"boatyard/web"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

const defaultListen = "127.0.0.1:7272"

const usage = `boatyard-bridge oversees several Boatyard instances.

  boatyard-bridge           run it
  boatyard-bridge token     show the access token to sign in with
  boatyard-bridge health    fail unless it runs here and answers
  boatyard-bridge version   show the version

Settings are environment variables:

  BRIDGE_DATA              where everything is kept (default: data)
  BRIDGE_LISTEN            address and port (default: 127.0.0.1:7272)
  BRIDGE_URL               the address people and instances use, https://…
                           (default: the one the browser uses)
  BRIDGE_TLS_CERT          certificate and key files, to serve https itself;
  BRIDGE_TLS_KEY           read again when they change
  BRIDGE_TRUSTED_PROXIES   addresses of proxies in front of it, with commas
  BRIDGE_REPO              GitHub repository to update from, owner/name
                           (default: szydlovski/boatyard)
`

func main() {
	var err error
	switch arg := strings.Join(os.Args[1:], " "); arg {
	case "":
		log := slog.New(slog.NewTextHandler(os.Stderr, nil))
		if err := start(log); err != nil {
			log.Error("Boatyard Bridge stopped", "err", err)
			os.Exit(1)
		}
	case "version", "--version":
		fmt.Println(version)
	case "token":
		var t string
		if t, err = accessToken(dataDir()); err == nil {
			fmt.Println(t)
		}
	case "health":
		err = health(context.Background())
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q; see boatyard-bridge help", arg)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "boatyard-bridge:", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func dataDir() string { return env("BRIDGE_DATA", "data") }

func accessToken(dir string) (string, error) {
	path := filepath.Join(dir, "access-token")
	b, err := os.ReadFile(path)
	if err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, nil
		}
		return "", fmt.Errorf("%s is empty: delete it to get a new token", path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	t := "pbt_" + secret.Token(32)
	return t, os.WriteFile(path, []byte(t+"\n"), 0o600)
}

func panel() fs.FS {
	if d := os.Getenv("BRIDGE_PANEL"); d != "" {
		return os.DirFS(d)
	}
	return web.BridgePanel()
}

// errAgain ends run for the version that was just installed.
var errAgain = errors.New("start again")

// start runs the version that Bridge last updated itself to, or this one.
func start(log *slog.Logger) error {
	dir, err := filepath.Abs(dataDir())
	if err != nil {
		return err
	}
	me, err := self.Start(dir, version, log)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go me.Prove(ctx, health)
	err = run(log, dir, me)
	stop()
	switch {
	case errors.Is(err, errAgain):
		return me.Again()
	case err != nil && me.Trial():
		me.Fail(err)
	}
	return err
}

func run(log *slog.Logger, dir string, me *self.Self) error {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(64 << 20) // it is meant for small servers
	}
	token, err := accessToken(dir)
	if err != nil {
		return err
	}
	box, err := secret.Open(filepath.Join(dir, "master.key"))
	if err != nil {
		return err
	}
	proxies, err := prefixes(os.Getenv("BRIDGE_TRUSTED_PROXIES"))
	if err != nil {
		return fmt.Errorf("BRIDGE_TRUSTED_PROXIES: %w", err)
	}
	st, err := bridge.OpenStore(filepath.Join(dir, "bridge.db"), box)
	if err != nil {
		return err
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := bridge.Setup(ctx, st); err != nil {
		return err
	}
	b, err := bridge.New(ctx, st, os.Getenv("BRIDGE_URL"), log)
	if err != nil {
		return err
	}
	var again atomic.Bool
	updates, err := bridge.NewUpdates(b, me, version, env("BRIDGE_REPO", "szydlovski/boatyard"), os.Getenv("BRIDGE_GITHUB"),
		func() { again.Store(true); stop() })
	if err != nil {
		return fmt.Errorf("BRIDGE_REPO: %w", err)
	}
	srv := &http.Server{
		Handler: bridge.NewServer(b, bridge.Options{Token: token, Version: version, Panel: panel(), Updates: updates,
			Proxies: func(a netip.Addr) bool {
				for _, p := range proxies {
					if p.Contains(a.Unmap()) {
						return true
					}
				}
				return false
			}}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	ln, err := net.Listen("tcp", env("BRIDGE_LISTEN", defaultListen))
	if err != nil {
		return err
	}
	scheme := "http"
	if cert, key := os.Getenv("BRIDGE_TLS_CERT"), os.Getenv("BRIDGE_TLS_KEY"); cert != "" || key != "" {
		c := &certificate{cert: cert, key: key, log: log}
		if _, err := c.get(nil); err != nil {
			return fmt.Errorf("the TLS certificate: %w", err)
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.get}
		scheme = "https"
	}

	var wg sync.WaitGroup
	wg.Go(func() { b.Run(ctx) })
	go updates.Run(ctx)
	wg.Go(func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})
	log.Info("Boatyard Bridge is ready", "version", version, "address", scheme+"://"+ln.Addr().String(), "token_file", filepath.Join(dir, "access-token"))
	if srv.TLSConfig != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	stop()
	wg.Wait()
	if again.Load() {
		return errAgain
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func prefixes(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, err
			}
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// certificate reads its files again when they change, looking at most once
// a minute.
type certificate struct {
	cert, key string
	log       *slog.Logger

	mu     sync.Mutex
	loaded *tls.Certificate
	mod    time.Time
	looked time.Time
}

func (c *certificate) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded != nil && time.Since(c.looked) < time.Minute {
		return c.loaded, nil
	}
	c.looked = time.Now()
	fi, err := os.Stat(c.cert)
	if err == nil && c.loaded != nil && fi.ModTime().Equal(c.mod) {
		return c.loaded, nil
	}
	var pair tls.Certificate
	if err == nil {
		pair, err = tls.LoadX509KeyPair(c.cert, c.key)
	}
	if err != nil {
		if c.loaded == nil {
			return nil, err
		}
		c.log.Warn("read the changed certificate; the old one stays", "err", err)
		return c.loaded, nil
	}
	c.loaded, c.mod = &pair, fi.ModTime()
	return c.loaded, nil
}
