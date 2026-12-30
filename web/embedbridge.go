//go:build embedbridge

package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist-bridge
var bridge embed.FS

// BridgePanel is Boatyard Bridge's built panel, or nil.
func BridgePanel() fs.FS {
	sub, err := fs.Sub(bridge, "dist-bridge")
	if err != nil {
		return nil
	}
	return sub
}
