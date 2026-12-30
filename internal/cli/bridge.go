package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"boatyard/internal/mcp"
)

const bridgeSends = `Every 30 seconds it gets:
  - this Boatyard's name, version and panel address
  - servers: name, state, OS, Docker version, size, and how busy they are
  - services: project, environment, name, kind, server, state, addresses,
    last deploy, CPU and memory
  - what needs attention, the state of backups and storage locations, sites
    that are down and when certificates expire
  - the alerts of this Boatyard
Never variables, service settings, compose files, logs, tokens, passwords or
backup keys. Bridge can't change or ask for anything here.`

type bridgeLink struct {
	Connected    bool      `json:"connected"`
	URL          string    `json:"url,omitempty"`
	Alerts       bool      `json:"alerts"`
	Removed      bool      `json:"removed,omitempty"`
	LastAccepted time.Time `json:"lastAccepted,omitzero"`
	FailingSince time.Time `json:"failingSince,omitzero"`
	Error        string    `json:"error,omitempty"`
	NoChannels   bool      `json:"noChannels,omitempty"`
}

// cmdBridge: boatyard bridge [join <code> | alerts on|off | leave]
func (a *app) cmdBridge(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("bridge", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	const path = "/system/bridge"
	var v bridgeLink
	show := func(err error) error {
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(v)
		}
		a.printBridge(v)
		return nil
	}
	switch {
	case len(pos) == 0:
		return show(c.JSON(ctx, "GET", path, nil, nil, &v))
	case pos[0] == "join" && len(pos) == 2:
		if !*yes {
			var to struct{ URL string }
			if err := c.JSON(ctx, "POST", path, nil, map[string]any{"code": pos[1], "check": true}, &to); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "This Boatyard would report to %s.\n%s\n", to.URL, bridgeSends)
			return errors.New("not connected yet: run it again with --yes")
		}
		return show(c.JSON(ctx, "POST", path, nil, map[string]any{"code": pos[1]}, &v))
	case pos[0] == "alerts" && len(pos) == 2 && (pos[1] == "on" || pos[1] == "off"):
		return show(c.JSON(ctx, "PUT", path, nil, map[string]any{"alerts": pos[1] == "on"}, &v))
	case pos[0] == "leave" && len(pos) == 1:
		if !*yes {
			return errors.New("Bridge forgets this Boatyard and its history, and a new code is needed to connect again: run it again with --yes")
		}
		return show(c.JSON(ctx, "DELETE", path, nil, nil, &v))
	}
	return errors.New("usage: boatyard bridge [join <code> | alerts on|off | leave]")
}

func (a *app) printBridge(v bridgeLink) {
	host := strings.TrimPrefix(strings.TrimPrefix(v.URL, "https://"), "http://")
	when := func(t time.Time) string { return t.Local().Format("2 Jan 15:04:05") }
	switch {
	case v.Removed:
		fmt.Fprintf(a.out, "%s has disconnected this Boatyard. Make a new join code there to connect again.\n", host)
		return
	case !v.Connected:
		fmt.Fprintln(a.out, "Not connected to a Boatyard Bridge. Make a join code there (Add instance), then: boatyard bridge join <code>")
		return
	case !v.FailingSince.IsZero():
		fmt.Fprintf(a.out, "Connected to %s, but no report has arrived since %s: %s\n", host, when(v.FailingSince), v.Error)
	case v.LastAccepted.IsZero():
		fmt.Fprintf(a.out, "Connected to %s. The first report is on its way.\n", host)
	default:
		fmt.Fprintf(a.out, "Connected to %s. Last report: %s\n", host, when(v.LastAccepted))
	}
	switch {
	case v.Alerts && v.NoChannels:
		fmt.Fprintln(a.out, "Notifications: this Boatyard sends them, until Bridge has somewhere to send them")
	case v.Alerts:
		fmt.Fprintln(a.out, "Notifications: through Bridge")
	default:
		fmt.Fprintln(a.out, "Notifications: this Boatyard sends them (boatyard bridge alerts on: through Bridge)")
	}
}
