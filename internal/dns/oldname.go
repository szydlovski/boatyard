package dns

import (
	"context"
	"fmt"
	"strings"

	"boatyard/internal/oldname"
)

// adopt puts the new name on what a server that was called Passify left at the
// provider: the mark on its DNS records, and the proxy its tunnel leads to.
// Until that worked no sync runs, which would take the records for someone
// else's.
func (m *Manager) adopt(ctx context.Context, cs []Connection) error {
	var due bool
	if err := m.getJSON(ctx, oldname.DNSKey, &due); err != nil || !due {
		return err
	}
	t, err := m.tunnel(ctx)
	if err != nil {
		return err
	}
	if t != nil {
		_, cf, err := m.cloudflareConn(ctx, t.ConnectionID)
		if err != nil {
			return err
		}
		cfg := map[string]any{"config": map[string]any{"ingress": []any{map[string]any{"service": t.Origin}}}}
		if _, err := cf.do(ctx, "PUT", "/accounts/"+t.AccountID+"/cfd_tunnel/"+t.ID+"/configurations", cfg); err != nil {
			return fmt.Errorf("lead the tunnel to the proxy's new name: %w", err)
		}
		if rest, ok := strings.CutPrefix(t.Name, "passify-"); ok { // the name it gets when nobody gives one
			t.Name = "boatyard-" + rest
			if _, err := cf.do(ctx, "PATCH", "/accounts/"+t.AccountID+"/cfd_tunnel/"+t.ID, map[string]any{"name": t.Name}); err != nil {
				m.log.Warn("rename the tunnel", "err", err)
			} else if err := m.putJSON(ctx, keyTunnel, t); err != nil {
				return err
			}
		}
	}
	tag, err := m.Tag(ctx)
	if err != nil {
		return err
	}
	_, id, _ := strings.Cut(tag, ":")
	old := "passify:" + id
	for _, c := range cs {
		p, err := m.client(c)
		if err != nil {
			return err
		}
		zs, err := p.Zones(ctx)
		if err != nil {
			return err
		}
		for _, z := range zs {
			recs, err := p.RecordsTagged(ctx, z.ID, old)
			if err != nil {
				return err
			}
			for _, r := range recs {
				r.Comment = strings.NewReplacer(old, tag, "managed by Passify", "managed by Boatyard").Replace(r.Comment)
				if err := p.Update(ctx, z.ID, r); err != nil {
					return fmt.Errorf("mark %s: %w", r.Name, err)
				}
			}
		}
	}
	return m.st.SetSetting(ctx, oldname.DNSKey, nil)
}
