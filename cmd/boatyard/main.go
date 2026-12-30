// boatyard is the command line for Boatyard: sign in to a server once, then
// deploy, follow logs, manage variables, or call any API operation.
package main

import (
	"os"

	"boatyard/internal/cli"
	"boatyard/internal/oldname"
)

func main() {
	oldname.Env()
	os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
