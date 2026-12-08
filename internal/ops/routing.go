package ops

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"

	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/store"
)

// Networks is the Docker side of app networks.
type Networks interface {
	EnsureNetwork(ctx context.Context, spec docker.NetworkSpec) error
}

// RestoreRouting rebuilds routing from state on boot (C23, D023): every
// environment's network exists, Caddy runs and joins each one, and Caddy
// serves exactly the routes in the database. A running Caddy keeps serving
// its last config until the new one loads.
func RestoreRouting(ctx context.Context, st *store.Store, nets Networks, c *caddy.Manager) error {
	envs, err := st.Environments(ctx)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(envs))
	for _, e := range envs {
		spec, err := NetworkSpec(e)
		if err != nil {
			return err
		}
		if err := nets.EnsureNetwork(ctx, spec); err != nil {
			return err
		}
		names = append(names, spec.Name)
	}
	if err := c.Ensure(ctx, names); err != nil {
		return err
	}
	return c.Sync(ctx, func(ctx context.Context) ([]caddy.Route, error) { return ServingRoutes(ctx, st) })
}

// NetworkSpec is the Docker network of an environment.
func NetworkSpec(e store.Environment) (docker.NetworkSpec, error) {
	subnet, err := netip.ParsePrefix(e.Subnet)
	if err != nil {
		return docker.NetworkSpec{}, fmt.Errorf("environment %s/%s subnet: %w", e.App, e.Name, err)
	}
	return docker.NetworkSpec{
		Name:   docker.NetworkName(e.App, e.Name),
		Subnet: subnet,
		Labels: map[string]string{docker.LabelApp: e.App, docker.LabelEnv: e.Name},
	}, nil
}

// ServingRoutes maps the database's serving routes to Caddy upstreams, each
// dialing its runtime generation's per-service alias (D015).
func ServingRoutes(ctx context.Context, st *store.Store) ([]caddy.Route, error) {
	rows, err := st.ServingRoutes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]caddy.Route, 0, len(rows))
	for _, r := range rows {
		out = append(out, caddy.Route{
			Host: r.Host,
			Dial: docker.UpstreamAlias(r.ActiveOpID, r.Service) + ":" + strconv.Itoa(r.Port),
		})
	}
	return out, nil
}
