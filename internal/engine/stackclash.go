package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"boatyard/internal/spec"
	"boatyard/internal/store"
)

// Docker Compose tells stacks apart by their project's name alone, and
// Boatyard makes that from the names of project, environment and service. Two
// that join into the same text (shop + eu-production, shop-eu + production)
// would be one stack to Docker: with one set of containers and one of data.

// stackSharers lists the other services whose stack has the same compose
// project on this view's server: those that run there, and with planned
// also those that would when they are deployed.
func (x *Engine) stackSharers(ctx context.Context, project, serviceID string, planned bool) ([]store.Service, error) {
	e := x.main
	all, err := e.st.Services(ctx, store.ServiceFilter{})
	if err != nil {
		return nil, err
	}
	var out []store.Service
	for _, o := range all {
		if o.Kind != spec.KindCompose || o.ID == serviceID {
			continue
		}
		rev := o.DeployedRevision
		if rev == 0 {
			rev = o.Revision
		}
		if o.Spec, err = e.st.Spec(ctx, o.ID, rev); errors.Is(err, store.ErrNotFound) {
			continue // deleted just now
		} else if err != nil {
			return nil, err
		}
		if composeProject(o) != project {
			continue
		}
		here := e.Placement(o.ID) == x.server
		if o.DeployedRevision == 0 {
			here = false
			if planned {
				id, err := e.ServerID(ctx, o.Spec.Server)
				here = err == nil && id == x.server
			}
			if !here { // a first deploy that failed may have left some
				cs, err := x.containers(ctx, o.ID)
				if err != nil {
					return nil, err
				}
				here = len(cs) > 0
			}
		}
		if here {
			out = append(out, o)
		}
	}
	return out, nil
}

func stackNames(list []store.Service) string {
	var names []string
	for _, s := range list {
		names = append(names, s.Project+"."+s.Environment+"."+s.Name)
	}
	return strings.Join(names, ", ")
}

// StackClash says why a stack can't get the name it has: s, with its spec,
// isn't deployed on the server the spec names, and another stack has the
// same compose project there.
func (e *Engine) StackClash(ctx context.Context, s store.Service, planned bool) error {
	if s.Spec == nil || s.Spec.Kind != spec.KindCompose {
		return nil
	}
	e = e.main
	id, err := e.ServerID(ctx, s.Spec.Server)
	if err != nil {
		return nil // told elsewhere
	}
	if s.DeployedRevision > 0 && e.Placement(s.ID) == id {
		return nil
	}
	x, err := e.on(ctx, id)
	if err != nil {
		return nil // away: the deploy looks again
	}
	list, err := x.stackSharers(ctx, composeProject(s), s.ID, planned)
	if err != nil || len(list) == 0 {
		return err
	}
	return fmt.Errorf("Docker would take this stack and %s for the same one, because both are called %s there: they would share containers and data. Give this one another name, or a compose.project of its own", stackNames(list), composeProject(s))
}
