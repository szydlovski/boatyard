//go:build !embedpanel

package web

import "io/fs"

// Panel is nil without -tags embedpanel; boatyard-server then serves web/dist or
// BOATYARD_PANEL from disk.
func Panel() fs.FS { return nil }
