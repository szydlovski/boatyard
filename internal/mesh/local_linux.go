package mesh

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"syscall"

	"github.com/jsimonetti/rtnetlink"
	"golang.org/x/sys/unix"
)

// LocalAddrs makes the loopback interface have exactly these of the mesh's
// addresses (and whatever else it has): what listens on them is reachable
// from this server's containers, and from other servers through the mesh.
func LocalAddrs(addrs []string) error {
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		return err
	}
	have, err := lo.Addrs()
	if err != nil {
		return err
	}
	var on, add, del []string
	for _, a := range have {
		if p, err := netip.ParsePrefix(a.String()); err == nil && Prefix.Contains(p.Addr()) {
			on = append(on, p.Addr().String())
		}
	}
	for _, a := range addrs {
		if !slices.Contains(on, a) {
			add = append(add, a)
		}
	}
	for _, a := range on {
		if !slices.Contains(addrs, a) {
			del = append(del, a)
		}
	}
	if len(add)+len(del) == 0 {
		return nil
	}
	c, err := rtnetlink.Dial(nil)
	if err != nil {
		return err
	}
	defer c.Close()
	msg := func(a string) *rtnetlink.AddressMessage {
		b := net.ParseIP(a).To4()
		return &rtnetlink.AddressMessage{Family: unix.AF_INET, PrefixLength: 32, Scope: unix.RT_SCOPE_HOST, Index: uint32(lo.Index),
			Attributes: &rtnetlink.AddressAttributes{Address: b, Local: b}}
	}
	for _, a := range add {
		if err := c.Address.New(msg(a)); err != nil && !errors.Is(err, syscall.EEXIST) {
			return fmt.Errorf("give this server the address %s: %w", a, err)
		}
	}
	for _, a := range del {
		if err := c.Address.Delete(msg(a)); err != nil && !errors.Is(err, syscall.EADDRNOTAVAIL) {
			return fmt.Errorf("take the address %s off: %w", a, err)
		}
	}
	return nil
}
