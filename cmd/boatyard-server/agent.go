package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"boatyard/internal/agent"
	"boatyard/internal/alert"
	"boatyard/internal/oldname"
)

const agentUsage = `boatyard-server agent: join this server to a main Boatyard.

  boatyard-server agent -server https://boatyard.example.com -token pfs_…

The agent reports this server's metrics and, unless -no-mesh is given,
joins the WireGuard mesh so the main Boatyard can run services here. That
needs root, Docker, and the ip command (iproute2); the WireGuard UDP port
is set on the main Boatyard (Servers → the server → Mesh).

The token comes from Servers → Add server in the main Boatyard's panel; it
can also be given as BOATYARD_AGENT_TOKEN, and the server as BOATYARD_SERVER.`

func agentCLI(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("BOATYARD_SERVER"), "URL of the main Boatyard")
	token := fs.String("token", os.Getenv("BOATYARD_AGENT_TOKEN"), "agent token (pfs_…)")
	dataDir := fs.String("data", envOr("BOATYARD_AGENT_DATA", oldname.Path("/opt/boatyard/agent", "/opt/boatyard/agent")), "where the agent keeps its WireGuard key and mesh state")
	noMesh := fs.Bool("no-mesh", false, "only report metrics; don't join the mesh")
	fs.Usage = func() { os.Stderr.WriteString(agentUsage + "\n") }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || *token == "" {
		fs.Usage()
		return errors.New("-server and -token are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	disks := []string{"/"}
	if _, err := os.Stat("/var/lib/docker"); err == nil {
		disks = append(disks, "/var/lib/docker")
	}
	a := &agent.Agent{Server: *server, Token: *token, Version: version, Disks: disks, Usage: alert.StatFS,
		DataDir: *dataDir, NoMesh: *noMesh,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	return a.Run(ctx)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
