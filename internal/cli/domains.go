package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"boatyard/internal/mcp"
)

// cmdDomains lists, adds or removes a service's domains by editing its
// spec, so a change is planned and deployed like any other.
func (a *app) cmdDomains(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("domains", flag.ContinueOnError)
	port := fs.Int("port", 0, "")
	path := fs.String("path", "", "")
	target := fs.String("target", "", "")
	noHTTPS := fs.Bool("no-https", false, "")
	noWait := fs.Bool("no-wait", false, "")
	private := fs.Bool("tailscale", false, "")
	remove := fs.Bool("remove", false, "")
	options := addOptionFlags(fs)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 && pos[0] == "cert" {
		if len(pos) != 2 {
			return errors.New("usage: boatyard domains cert <host>")
		}
		return a.issueCert(ctx, c, pos[1], *noWait)
	}
	if len(pos) > 0 && pos[0] == "password" {
		if len(pos) != 2 {
			return errors.New("usage: boatyard domains password <service> [--remove]")
		}
		return a.domainPassword(ctx, c, pos[1], *remove)
	}
	const use = "usage: boatyard domains <service> | domains add <service> <host> [--port N] [--path /api] [--target svc] [--tailscale] [--no-https] [options] | domains set <service> <host> [options] | domains remove <service> <host> [--path /api] | domains password <service> | domains cert <host> (options: boatyard help)"
	if len(pos) == 0 {
		return errors.New(use)
	}
	verb := "list"
	if pos[0] == "add" || pos[0] == "set" || pos[0] == "remove" || pos[0] == "rm" {
		verb, pos = pos[0], pos[1:]
		if len(pos) != 2 {
			return errors.New(use)
		}
	} else if len(pos) != 1 {
		return errors.New(use)
	}
	svc := url.PathEscape(pos[0])
	var cur struct {
		Revision int            `json:"revision"`
		URLs     []string       `json:"urls"`
		Spec     map[string]any `json:"spec"`

		PrivateURL     string `json:"privateUrl"`
		PrivateDomains []struct {
			Host, CertState, CertError, DNS, DNSMessage string
		} `json:"privateDomains"`
	}
	if err := c.JSON(ctx, "GET", "/services/"+svc, nil, nil, &cur); err != nil {
		return err
	}
	doms, _ := cur.Spec["domains"].([]any)
	net, _ := cur.Spec["tailscale"].(map[string]any)
	closed, _ := net["domains"].([]any) // open on the Tailscale network only
	if verb == "list" {
		if a.json {
			return a.printJSON(map[string]any{"domains": doms, "urls": cur.URLs, "tailscaleDomains": closed, "privateUrl": cur.PrivateURL})
		}
		if len(doms)+len(closed) == 0 {
			fmt.Fprintf(a.out, "%s has no domains. Add one: boatyard domains add %s <host>\n", pos[0], pos[0])
			return nil
		}
		w := a.table()
		fmt.Fprintln(w, "HOST\tPATHS\tPORT\tHTTPS\tOPTIONS")
		for i, d := range slices.Concat(doms, closed) {
			m, _ := d.(map[string]any)
			host, _ := m["host"].(string)
			if host == "" {
				host = "(platform address)"
			}
			paths := "/"
			if ps, _ := m["paths"].([]any); len(ps) > 0 {
				var s []string
				for _, p := range ps {
					s = append(s, fmt.Sprint(p))
				}
				paths = strings.Join(s, ",")
			}
			https := "yes"
			if v, ok := m["https"].(bool); ok && !v {
				https = "no"
			}
			p := "-"
			if n, ok := m["port"].(float64); ok && n > 0 {
				p = fmt.Sprint(int(n))
			}
			notes := domainNotes(m)
			if i >= len(doms) {
				notes = "Tailscale only"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", host, paths, p, https, notes)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		for _, u := range cur.URLs {
			fmt.Fprintln(a.out, u)
		}
		if cur.PrivateURL != "" {
			fmt.Fprintln(a.out, cur.PrivateURL, "(Tailscale only)")
		}
		for _, d := range cur.PrivateDomains {
			switch {
			case d.DNS != "" && !slices.Contains([]string{"ok", "created", "updated"}, d.DNS):
				fmt.Fprintf(a.out, "%s: %s\n", d.Host, d.DNSMessage)
			case d.CertState == "issuing":
				fmt.Fprintf(a.out, "%s: its certificate is on the way\n", d.Host)
			case d.CertError != "":
				fmt.Fprintf(a.out, "%s: no certificate: %s\n", d.Host, d.CertError)
			}
		}
		return nil
	}

	host := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(pos[1], "https://"), "http://"), "/"))
	if host == "platform" {
		host = ""
	}
	samePath := func(m map[string]any) bool {
		ps, _ := m["paths"].([]any)
		if *path == "" {
			return len(ps) == 0
		}
		return len(ps) > 0 && fmt.Sprint(ps[0]) == *path
	}
	same := func(d any) bool {
		m, _ := d.(map[string]any)
		h, _ := m["host"].(string)
		return h == host && samePath(m)
	}
	idx := slices.IndexFunc(doms, same)
	at := slices.IndexFunc(closed, same)
	setClosed := func(ds []any) {
		if net == nil {
			net = map[string]any{}
		}
		if net["domains"] = ds; len(ds) == 0 {
			delete(net, "domains")
		}
		cur.Spec["tailscale"] = net
	}
	// Adding a domain the other way moves it: it is public or it isn't.
	switch {
	case verb == "add" && *private:
		if at >= 0 {
			fmt.Fprintf(a.out, "%s already opens at %s%s on Tailscale\n", pos[0], host, *path)
			return nil
		}
		if *noHTTPS || fs.NFlag() > given(fs, "tailscale", "port", "path", "target", "no-wait") {
			return errors.New("--tailscale goes with --port, --path and --target only")
		}
		d := map[string]any{"host": host}
		if idx >= 0 {
			was := doms[idx].(map[string]any)
			for _, k := range []string{"port", "target", "paths"} {
				if v, ok := was[k]; ok {
					d[k] = v
				}
			}
			doms = slices.Delete(doms, idx, idx+1)
		}
		if *port == 0 && d["port"] == nil {
			*port = firstPort(slices.Concat(doms, closed))
		}
		if *port > 0 {
			d["port"] = *port
		}
		if kind, _ := cur.Spec["kind"].(string); d["port"] == nil && kind != "static" && kind != "bucket" {
			return fmt.Errorf("pass the port %s listens on, e.g. --port 3000", pos[0])
		}
		if *path != "" {
			d["paths"] = []string{*path}
		}
		if *target != "" {
			d["target"] = *target
		}
		setClosed(append(closed, d))
		verb = "private"
	case verb == "add" && at >= 0:
		return fmt.Errorf("%s%s opens on Tailscale only. To open it to everyone, take it away first: boatyard domains remove %s %s", host, *path, pos[0], host)
	case verb == "set" && idx < 0 && at >= 0:
		d := closed[at].(map[string]any)
		if *noHTTPS || *port == 0 && *target == "" || fs.NFlag() > given(fs, "port", "path", "target", "no-wait") {
			return errors.New("a domain that opens on Tailscale only takes --port and --target, no other options")
		}
		if *port > 0 {
			d["port"] = *port
		}
		if *target != "" {
			d["target"] = *target
		}
		verb = "private"
	case (verb == "remove" || verb == "rm") && idx < 0 && at >= 0:
		setClosed(slices.Delete(closed, at, at+1))
		verb = "private-gone"
	}
	switch verb {
	case "private", "private-gone":
	case "add":
		if idx >= 0 {
			fmt.Fprintf(a.out, "%s already answers at %s%s; change it with boatyard domains set\n", pos[0], firstOf(host, "its platform address"), *path)
			return nil
		}
		kind, _ := cur.Spec["kind"].(string)
		d := map[string]any{"host": host}
		if _, err := options(d); err != nil {
			return err
		}
		if d["redirect"] != nil {
			*port = 0
		} else if *port == 0 && kind != "static" {
			// The port the service already listens on, when it has a domain.
			*port = firstPort(doms)
			if *port == 0 {
				return fmt.Errorf("pass the port %s listens on, e.g. --port 3000", pos[0])
			}
		}
		if *port > 0 {
			d["port"] = *port
		}
		if *path != "" {
			d["paths"] = []string{*path}
		}
		if *target != "" {
			d["target"] = *target
		}
		if *noHTTPS {
			d["https"] = false
		}
		guarded := d["access"] != nil || d["allow"] != nil || d["open"] != nil
		for _, x := range doms { // a host has one protection
			if m, _ := x.(map[string]any); !guarded && sameServed(m, d) {
				copyGuard(d, m)
			}
		}
		doms = append(doms, d)
		shareGuard(doms, d)
	case "set":
		if idx < 0 {
			return fmt.Errorf("%s has no domain %s%s; add it with boatyard domains add", pos[0], firstOf(host, "(platform address)"), *path)
		}
		d := doms[idx].(map[string]any)
		changed, err := options(d)
		if err != nil {
			return err
		}
		if *port > 0 {
			d["port"], changed = *port, true
		}
		if *target != "" {
			d["target"], changed = *target, true
		}
		if *noHTTPS {
			d["https"], changed = false, true
		}
		if !changed {
			return errors.New("nothing to change; see the options in boatyard help")
		}
		shareGuard(doms, d)
	default:
		if idx < 0 {
			return fmt.Errorf("%s has no domain %s%s", pos[0], firstOf(host, "(platform address)"), *path)
		}
		doms = slices.Delete(doms, idx, idx+1)
	}
	if len(doms) == 0 {
		delete(cur.Spec, "domains")
	} else {
		cur.Spec["domains"] = doms
	}
	var res struct {
		Operation *operation `json:"operation"`
		Plan      struct {
			Warnings []string `json:"warnings"`
		} `json:"plan"`
	}
	if err := c.JSON(ctx, "PUT", "/services/"+svc+"/spec", url.Values{"deploy": {"1"}}, map[string]any{"spec": cur.Spec, "revision": cur.Revision}, &res); err != nil {
		return err
	}
	for _, w := range res.Plan.Warnings {
		fmt.Fprintln(a.out, "Note:", w)
	}
	if res.Operation == nil {
		fmt.Fprintln(a.out, "Saved; nothing to deploy.")
		return nil
	}
	if *noWait {
		fmt.Fprintf(a.out, "%s %s started: %s\n", res.Operation.Kind, res.Operation.Target, res.Operation.ID)
		return nil
	}
	if err := a.follow(ctx, c, *res.Operation); err != nil {
		return err
	}
	if verb == "private" {
		fmt.Fprintf(a.out, "https://%s opens only from devices on your Tailscale network. A new certificate takes a minute or two; boatyard domains %s says how it goes.\n", host, pos[0])
	}
	if verb == "add" && host != "" {
		fmt.Fprintf(a.out, "It answers once %s points at the server (Boatyard writes the record when it manages the zone's DNS).\n", host)
	}
	return nil
}

// given counts which of the named flags were passed.
func given(fs *flag.FlagSet, names ...string) (n int) {
	fs.Visit(func(f *flag.Flag) {
		if slices.Contains(names, f.Name) {
			n++
		}
	})
	return n
}

// firstPort is the port of the first domain that has one.
func firstPort(doms []any) int {
	for _, x := range doms {
		if m, _ := x.(map[string]any); m != nil {
			if n, ok := m["port"].(float64); ok && n > 0 {
				return int(n)
			}
		}
	}
	return 0
}

// issueCert gets a host's certificate through its DNS zone, before the
// host points at the server, and waits for it.
func (a *app) issueCert(ctx context.Context, c *mcp.Client, host string, noWait bool) error {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "https://"), "/"))
	type cert struct {
		Issuer   string    `json:"issuer"`
		NotAfter time.Time `json:"notAfter"`
		State    string    `json:"state"`
		Message  string    `json:"message"`
	}
	var got cert
	if err := c.JSON(ctx, "POST", "/certificates", nil, map[string]any{"host": host}, &got); err != nil {
		return err
	}
	if !noWait {
		fmt.Fprintf(a.err, "Getting a certificate for %s through its DNS zone…\n", host)
		for deadline := time.Now().Add(11 * time.Minute); got.State == "issuing"; {
			if time.Now().After(deadline) {
				return fmt.Errorf("%s: still waiting for the certificate; see it with boatyard op proxy.certificates", host)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(a.poll):
			}
			var all map[string]cert
			if err := c.JSON(ctx, "GET", "/certificates", nil, nil, &all); err != nil {
				return err
			}
			got = all[host]
		}
	}
	if a.json {
		return a.printJSON(got)
	}
	switch {
	case got.State == "issuing":
		fmt.Fprintf(a.out, "Started; boatyard op proxy.certificates shows how it went.\n")
	case got.State == "error":
		return fmt.Errorf("%s: %s", host, got.Message)
	default:
		fmt.Fprintf(a.out, "%s has a certificate from %s until %s. HTTPS works here as soon as its DNS points at the server.\n", host, got.Issuer, got.NotAfter.Format("2006-01-02"))
	}
	return nil
}
