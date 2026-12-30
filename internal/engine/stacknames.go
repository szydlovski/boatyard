package engine

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"boatyard/internal/ops"
	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// Names inside an environment. Docker Compose lets every container answer to
// the plain name of its service on each network it is on, so on the network
// that an environment shares, two stacks with a "db" both answer to "db", and
// Docker hands out either. Three things keep them apart:
//
//   - A container is given its own stack's services as links. A link is looked
//     up before the names on a network. It leads to a name only that stack's
//     service has (composeAlias), so it reaches all of its replicas.
//   - A stack's service gives up a name that another service of the
//     environment has (dropNames).
//   - An app deployed next to a stack that still answers to such a name gets
//     a link to the right one (nameLinks).

// ownNamesLabel marks the containers of a stack whose services all have the
// name their links lead to.
const ownNamesLabel = "dev.boatyard.names"

// ownName is a name on the environment's network that only this service has.
func ownName(serviceID string) string { return strings.ReplaceAll(serviceID, "_", "-") }

// takenNames are the names that the apps and databases of s's environment
// answer to, s and the stacks left out.
func (e *Engine) takenNames(ctx context.Context, s store.Service) (map[string]bool, error) {
	list, err := e.st.Services(ctx, store.ServiceFilter{EnvID: s.EnvID})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, o := range list {
		if o.ID == s.ID || o.Kind == spec.KindCompose || o.Kind == spec.KindStatic {
			continue
		}
		out[o.Name] = true
		sp := o.Spec
		if sp == nil {
			full, err := e.st.Service(ctx, o.ID)
			if err != nil {
				return nil, err
			}
			sp = full.Spec
		}
		if sp != nil {
			for _, a := range sp.Aliases {
				out[a] = true
			}
		}
	}
	return out, nil
}

// stackLinks are the links, "target:name", that lead a container of a stack
// to the stack's own services.
func stackLinks(serviceID string, services []string) []string {
	var out []string
	for _, name := range services {
		out = append(out, composeAlias(serviceID, name)+":"+name)
	}
	sort.Strings(out)
	return out
}

// nameLinks are links to the apps and databases of s's environment on this
// server whose name a compose stack answers to as well. own are names that s
// has for itself.
func (e *Engine) nameLinks(ctx context.Context, rep *ops.Reporter, s store.Service, own []string) []string {
	net := envNetwork(s.EnvID)
	list, err := e.docker.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("network", net)})
	if err != nil {
		return nil // the names work as they always did
	}
	stacks := map[string]bool{}
	for _, c := range list.Items {
		if name := c.Labels[composeServiceLabel]; name != "" && c.Labels[LabelService] != s.ID {
			stacks[name] = true
		}
	}
	links := map[string]string{}
	for _, c := range list.Items {
		id, name := c.Labels[LabelService], c.Labels[LabelName]
		if id == "" || id == s.ID || c.Labels[composeServiceLabel] != "" || !stacks[name] || slices.Contains(own, name) {
			continue
		}
		in, err := e.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil || in.Container.NetworkSettings == nil {
			continue
		}
		ep := in.Container.NetworkSettings.Networks[net]
		if ep == nil || !slices.Contains(ep.Aliases, name) {
			continue // a container that doesn't serve
		}
		if !slices.Contains(ep.Aliases, ownName(id)) {
			// Started by an older Boatyard. A link that leads nowhere is worse
			// than none.
			rep.Logf("warning: a compose stack here has a service called %s too, and connections to %s may reach either; deploy %s again, then this", name, name, name)
			continue
		}
		links[name] = ownName(id) + ":" + name
	}
	var out []string
	for _, l := range links {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// dropNames takes names off the containers of a stack, before they start.
// Compose can't be told to leave them out, and Docker can't change a
// container's names but by joining the network again.
func (e *Engine) dropNames(ctx context.Context, s store.Service, names map[string]bool) error {
	list, err := e.stackContainers(ctx, s)
	if err != nil {
		return err
	}
	net := envNetwork(s.EnvID)
	for _, c := range list {
		if !names[c.Labels[composeServiceLabel]] {
			continue
		}
		in, err := e.docker.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if in.Container.NetworkSettings == nil {
			continue
		}
		ep := in.Container.NetworkSettings.Networks[net]
		if ep == nil || !slices.ContainsFunc(ep.Aliases, func(a string) bool { return names[a] }) {
			continue
		}
		var keep []string
		for _, a := range ep.Aliases {
			if !names[a] && !strings.HasPrefix(c.ID, a) {
				keep = append(keep, a)
			}
		}
		if _, err := e.docker.NetworkDisconnect(ctx, net, client.NetworkDisconnectOptions{Container: c.ID}); err != nil {
			return err
		}
		if _, err := e.docker.NetworkConnect(ctx, net, client.NetworkConnectOptions{Container: c.ID,
			EndpointConfig: &network.EndpointSettings{Aliases: keep, Links: ep.Links}}); err != nil {
			return err
		}
	}
	return nil
}
