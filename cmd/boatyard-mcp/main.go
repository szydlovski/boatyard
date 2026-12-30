// boatyard-mcp is Boatyard's MCP server for agents. It speaks MCP on stdio and
// drives a running boatyard-server through its HTTP API.
//
//	BOATYARD_URL    daemon address (default http://127.0.0.1:7171)
//	BOATYARD_TOKEN  API token; else read from BOATYARD_TOKEN_FILE,
//	               else $BOATYARD_DATA/api-token (BOATYARD_DATA defaults to "data")
//	BOATYARD_ACTOR  who the activity feed says acted (default "Claude via MCP")
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"boatyard/internal/mcp"
	"boatyard/internal/oldname"
)

func main() {
	oldname.Env()
	log.SetFlags(0)
	log.SetPrefix("boatyard-mcp: ")
	// stdout is the MCP channel; anything for people goes to stderr.
	log.SetOutput(os.Stderr)

	baseURL := flag.String("url", env("BOATYARD_URL", "http://127.0.0.1:7171"), "Boatyard API address")
	tokenFile := flag.String("token-file", "", "file holding the API token (default: $BOATYARD_TOKEN_FILE or $BOATYARD_DATA/api-token)")
	actor := flag.String("actor", env("BOATYARD_ACTOR", mcp.DefaultActor), "name shown in the activity feed")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println("boatyard-mcp", mcp.Version)
		return
	}

	token, err := loadToken(*tokenFile)
	if err != nil {
		log.Fatal(err)
	}
	c := &mcp.Client{BaseURL: *baseURL, Token: token, Actor: *actor}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := mcp.NewServer(c).Run(ctx, &sdk.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func loadToken(file string) (string, error) {
	if t := strings.TrimSpace(os.Getenv("BOATYARD_TOKEN")); t != "" && file == "" {
		return t, nil
	}
	if file == "" {
		file = os.Getenv("BOATYARD_TOKEN_FILE")
	}
	if file == "" {
		file = filepath.Join(env("BOATYARD_DATA", "data"), "api-token")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("no API token: set BOATYARD_TOKEN, or BOATYARD_TOKEN_FILE / BOATYARD_DATA so %s can be read (%v)", file, err)
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", fmt.Errorf("token file %s is empty", file)
	}
	return t, nil
}
