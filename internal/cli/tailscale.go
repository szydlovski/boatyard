package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"boatyard/internal/mcp"
)

type tailscaleNode struct {
	Hostname  string     `json:"hostname"`
	State     string     `json:"state"`
	LoginURL  string     `json:"loginUrl"`
	Name      string     `json:"name"`
	Error     string     `json:"error"`
	KeyExpiry *time.Time `json:"keyExpiry"`
	Service   string     `json:"service"`
	URL       string     `json:"url"`
}

type tailscaleInfo struct {
	Enabled  bool            `json:"enabled"`
	KeyKind  string          `json:"keyKind"`
	Tags     []string        `json:"tags"`
	Panel    bool            `json:"panel"`
	PanelURL string          `json:"panelUrl"`
	Device   tailscaleNode   `json:"device"`
	Services []tailscaleNode `json:"services"`
	Devices  []struct {
		Name, OS string
		Online   bool
	} `json:"devices"`
	Reach []struct {
		From, Device string
		Port         int
		Known        bool
	} `json:"reach"`
	Domains []tailscaleDomain `json:"domains"`
	Policy  string            `json:"policy"`
}

type tailscaleDomain struct {
	Host        string `json:"host"`
	URL         string `json:"url"`
	Service     string `json:"service"`
	Device      string `json:"device"`
	Port        int    `json:"port"`
	DeviceHTTPS bool   `json:"deviceHttps"`
	CertState   string `json:"certState"`
	CertError   string `json:"certError"`
	DNS         string `json:"dns"`
	DNSMessage  string `json:"dnsMessage"`
}

// cmdTailscale: boatyard tailscale [on | off | key | panel on|off | domain … | policy | leave]
func (a *app) cmdTailscale(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("tailscale", flag.ContinueOnError)
	name := fs.String("name", "", "")
	tags := fs.String("tags", "", "")
	remove := fs.Bool("remove", false, "")
	yes := fs.Bool("yes", false, "")
	https := fs.Bool("https", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	const path = "/system/tailscale"
	do := func(method string, body map[string]any) error {
		var v tailscaleInfo
		if a.json {
			var raw any
			if err := c.JSON(ctx, method, path, nil, bodyOrNil(body), &raw); err != nil {
				return err
			}
			return a.printJSON(raw)
		}
		if err := c.JSON(ctx, method, path, nil, bodyOrNil(body), &v); err != nil {
			return err
		}
		// The sign-in link takes a moment to come.
		for i := 0; i < 15 && v.Enabled && v.Device.State == "starting"; i++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(a.poll):
			}
			v = tailscaleInfo{}
			if err := c.JSON(ctx, "GET", path, nil, nil, &v); err != nil {
				return err
			}
		}
		return a.printTailscale(v)
	}
	switch {
	case len(pos) == 0:
		return do("GET", nil)
	case pos[0] == "on" && len(pos) == 1:
		b := map[string]any{"enabled": true}
		if *name != "" {
			b["hostname"] = *name
		}
		return do("PUT", b)
	case pos[0] == "off" && len(pos) == 1:
		return do("PUT", map[string]any{"enabled": false})
	case pos[0] == "panel" && len(pos) == 2 && (pos[1] == "on" || pos[1] == "off"):
		return do("PUT", map[string]any{"panel": pos[1] == "on"})
	case pos[0] == "domain" && (len(pos) == 4 && pos[1] == "add" || len(pos) == 3 && (pos[1] == "remove" || pos[1] == "rm")):
		// The list is sent whole.
		var v tailscaleInfo
		if err := c.JSON(ctx, "GET", path, nil, nil, &v); err != nil {
			return err
		}
		list, found := []map[string]any{}, false
		for _, d := range v.Domains {
			switch {
			case strings.EqualFold(d.Host, pos[2]) && d.Service != "":
				return fmt.Errorf("%s belongs to %s: change it with boatyard domains", d.Host, d.Service)
			case strings.EqualFold(d.Host, pos[2]):
				found = true
			case d.Service == "":
				list = append(list, map[string]any{"host": d.Host, "device": d.Device, "port": d.Port, "https": d.DeviceHTTPS})
			}
		}
		if pos[1] == "add" {
			device, p, err := net.SplitHostPort(pos[3])
			port, bad := strconv.Atoi(p)
			if err != nil || bad != nil {
				return fmt.Errorf("%q must be a device and a port, such as nas:5000", pos[3])
			}
			list = append(list, map[string]any{"host": pos[2], "device": device, "port": port, "https": *https})
		} else if !found {
			return fmt.Errorf("no domain %s leads to a device", pos[2])
		}
		return do("PUT", map[string]any{"domains": list})
	case pos[0] == "key" && len(pos) == 1:
		b := map[string]any{"key": ""}
		if !*remove {
			fmt.Fprint(a.err, "OAuth client secret or auth key: ")
			k, err := io.ReadAll(io.LimitReader(a.in, 4096))
			if err != nil {
				return err
			}
			if b["key"] = strings.TrimSpace(string(k)); b["key"] == "" {
				return errors.New("no key given (--remove forgets the current one)")
			}
			fmt.Fprintln(a.err)
		}
		if *tags != "" {
			b["tags"] = strings.Split(*tags, ",")
		}
		return do("PUT", b)
	case pos[0] == "policy" && len(pos) == 1:
		var v tailscaleInfo
		if err := c.JSON(ctx, "GET", path, nil, nil, &v); err != nil {
			return err
		}
		fmt.Fprint(a.out, v.Policy)
		return nil
	case pos[0] == "leave" && len(pos) == 1:
		if !*yes {
			return errors.New("private addresses stop working, and so do backups and services that use a device there: run it again with --yes")
		}
		return do("DELETE", nil)
	}
	return errors.New("usage: boatyard tailscale [on [--name boatyard] | off | key [--tags tag:boatyard] [--remove] | panel on|off | domain add <host> <device:port> [--https] | domain remove <host> | policy | leave]")
}

// bodyOrNil keeps a nil map from being sent as "null".
func bodyOrNil(b map[string]any) any {
	if b == nil {
		return nil
	}
	return b
}

func (a *app) printTailscale(v tailscaleInfo) error {
	if !v.Enabled {
		fmt.Fprintln(a.out, "Not on a Tailscale network. To join yours: boatyard tailscale on")
		return nil
	}
	say := func(n tailscaleNode, what string) {
		switch n.State {
		case "running":
			fmt.Fprintf(a.out, "%s: connected as %s\n", what, n.Name)
		case "login":
			fmt.Fprintf(a.out, "%s: sign it in at %s\n", what, firstOf(n.LoginURL, "the link in the panel, under Settings → Tailscale"))
		case "approval":
			fmt.Fprintf(a.out, "%s: waits for your approval at https://console.tailscale.com/admin/machines\n", what)
		case "error":
			fmt.Fprintf(a.out, "%s: %s\n", what, n.Error)
		default:
			fmt.Fprintf(a.out, "%s: %s\n", what, n.State)
		}
	}
	say(v.Device, "This server")
	switch {
	case v.PanelURL != "":
		fmt.Fprintln(a.out, "Panel:", v.PanelURL)
	case v.Panel:
		fmt.Fprintln(a.out, "Panel: opens there once this server is connected")
	}
	for _, n := range v.Services {
		say(n, n.Service)
	}
	for _, d := range v.Domains {
		to := d.Service
		if d.Device != "" {
			to = net.JoinHostPort(d.Device, strconv.Itoa(d.Port))
		}
		fmt.Fprintf(a.out, "%s → %s\n", d.URL, to)
		if d.DNS != "" && !slices.Contains([]string{"ok", "created", "updated"}, d.DNS) {
			fmt.Fprintf(a.out, "  DNS: %s\n", d.DNSMessage)
		}
		switch {
		case d.CertState == "issuing":
			fmt.Fprintln(a.out, "  its certificate is on the way")
		case d.CertState == "no_zone":
			fmt.Fprintln(a.out, "  no certificate: no connected DNS zone covers it")
		case d.CertError != "":
			fmt.Fprintf(a.out, "  no new certificate: %s\n", d.CertError)
		}
	}
	if len(v.Devices) > 0 {
		fmt.Fprintln(a.out)
		w := a.table()
		fmt.Fprintln(w, "DEVICE\tOS\tSTATE")
		for _, d := range v.Devices {
			state := "offline"
			if d.Online {
				state = "online"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", d.Name, d.OS, state)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(v.Reach) > 0 {
		fmt.Fprintln(a.out)
	}
	for _, r := range v.Reach {
		note := ""
		if !r.Known {
			note = " (not on the network)"
		}
		fmt.Fprintf(a.out, "%s → %s:%d%s\n", r.From, r.Device, r.Port, note)
	}
	return nil
}
