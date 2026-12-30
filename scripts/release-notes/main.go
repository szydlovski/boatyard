// Command release-notes prints one version's section of CHANGELOG.md, the
// text of its GitHub release. Boatyard Bridge has its own file. It fails when the section is missing or empty,
// so no version is published without saying what it changes:
//
//	go run ./scripts/release-notes v1.2.3 > notes.md
//	go run ./scripts/release-notes bridge-v0.1.0 > notes.md
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"boatyard/internal/changelog"
)

func main() {
	if err := run(os.Args[1:], "CHANGELOG.md"); err != nil {
		fmt.Fprintln(os.Stderr, "release-notes:", err)
		os.Exit(1)
	}
}

func run(args []string, file string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: release-notes <version>")
	}
	version, isBridge := strings.CutPrefix(args[0], "bridge-")
	if isBridge {
		file = filepath.Join(filepath.Dir(file), "cmd", "boatyard-bridge", "CHANGELOG.md")
	}
	md, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	notes, err := changelog.For(string(md), version)
	if err != nil {
		return err
	}
	_, err = fmt.Println(notes)
	return err
}
