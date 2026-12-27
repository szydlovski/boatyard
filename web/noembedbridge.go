//go:build !embedbridge

package web

import "io/fs"

// BridgePanel is nil without -tags embedbridge; set BRIDGE_PANEL then.
func BridgePanel() fs.FS { return nil }
