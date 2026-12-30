package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"boatyard/internal/changelog"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// oldest is the first version that finds a server's data where it is now. An
// older one would start empty next to it.
const oldest = "2.8.0"

func tooOld(ver string) error {
	if !changelog.Newer(oldest, ver) {
		return nil
	}
	return errf(409, "too_old", "restore a backup on a server with that version instead", "%s can't read this server's data: %s is the oldest version it can go back to", ver, oldest)
}

// refuseOlder stops the installation of a version older than the running one
// until the person says yes. An older version ignores settings it doesn't
// know, and for some of them that means a site that was closed is open.
func (s *Server) refuseOlder(ctx context.Context, ver string) error {
	if !changelog.Newer(s.version, ver) {
		return nil
	}
	msg := fmt.Sprintf("%s is older than %s, which runs now. It ignores settings it doesn't know", ver, s.version)
	lost, err := s.lostSettings(ctx, ver)
	switch {
	case err != nil:
		return err
	case len(lost) > 0:
		msg += ". " + strings.Join(lost, ". ") + ". Saving one of these services there removes its settings for good"
	}
	return errf(409, "older_version", "to install it anyway, add older=1 (boatyard update --older)", "%s", msg)
}

// lostSettings says what an older version would do differently here, the
// domains that would stand open first.
func (s *Server) lostSettings(ctx context.Context, ver string) ([]string, error) {
	if !changelog.Newer(privateDomainsSince, ver) {
		return nil, nil
	}
	before25 := changelog.Newer(tailscaleSince, ver)
	before2 := changelog.Newer("2.0.0", ver)
	services, err := s.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return nil, err
	}
	var open, redirects, buckets, private, names, sites []string
	add := func(to *[]string, name string) {
		if !slices.Contains(*to, name) {
			*to = append(*to, name)
		}
	}
	for _, v := range services {
		// What is saved, and what runs until the next deploy.
		for _, rev := range slices.Compact([]int{v.Revision, v.DeployedRevision}) {
			if rev == 0 {
				continue
			}
			sp, err := s.st.Spec(ctx, v.ID, rev)
			if err != nil {
				return nil, err
			}
			if sp.Tailscale != nil && before25 {
				add(&private, target(v))
			}
			for _, d := range sp.TailscaleDomains() {
				add(&names, d.Host)
			}
			// Without a domain it knows, it gives a static site its generated address.
			if sp.Kind == spec.KindStatic && len(sp.Served()) == 0 && sp.OnTailscale() && (before25 || sp.PrivateAddress() == nil) {
				add(&sites, target(v))
			}
			if !before2 {
				continue
			}
			for _, d := range sp.Domains {
				name := d.Host
				if d.Platform() {
					name = "the generated address of " + target(v)
				}
				if (d.Access != "" && d.Access != spec.AccessPublic) || len(d.Allow) > 0 {
					add(&open, name)
				}
				if d.Redirect != nil {
					add(&redirects, name)
				}
			}
			if sp.Bucket != nil && sp.Bucket.Shared {
				add(&buckets, target(v))
			}
		}
	}
	var out []string
	if len(open) > 0 {
		out = append(out, "Open to everyone, without their password, sign-in or address list: "+strings.Join(open, ", "))
	}
	if len(sites) > 0 && s.eng.PlatformDomain(ctx) != "" {
		out = append(out, "Open to everyone at their generated address, instead of on Tailscale only: "+strings.Join(sites, ", "))
	}
	if len(redirects) > 0 {
		out = append(out, "No longer redirected: "+strings.Join(redirects, ", "))
	}
	if len(buckets) > 0 {
		out = append(out, "Shared buckets that can't be deployed: "+strings.Join(buckets, ", "))
	}
	if len(private) > 0 {
		out = append(out, "Without their Tailscale address and the devices they reach there: "+strings.Join(private, ", "))
	}
	if s.tailnet != nil {
		for _, d := range s.tailnet.DeviceDomains() {
			add(&names, d.Host)
		}
	}
	if len(names) > 0 {
		out = append(out, "Domains that open on Tailscale only stop answering: "+strings.Join(names, ", "))
	}
	return out, nil
}

// privateDomainsSince is the first version with domains that only open on
// the Tailscale network.
const privateDomainsSince = "2.6.0"

// tailscaleSince is the first version with Tailscale.
const tailscaleSince = "2.5.0"
