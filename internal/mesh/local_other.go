//go:build !linux

package mesh

import "errors"

// LocalAddrs is Linux only.
func LocalAddrs(addrs []string) error {
	if len(addrs) == 0 {
		return nil
	}
	return errors.New("connecting apps to Tailscale devices needs Linux")
}
