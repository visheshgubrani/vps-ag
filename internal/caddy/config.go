// Package caddy renders kajo's Caddy config and owns the Caddy container,
// which the daemon configures only through the admin API on a unix socket
// (D005, D015).
package caddy

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"slices"
)

// Route sends one host to one upstream.
type Route struct {
	Host string
	Dial string // UpstreamAlias:port
}

// RenderOptions shape the parts of the config that are not routes.
type RenderOptions struct {
	// AdminListen is the admin address inside the container, a unix socket
	// with its file mode, such as "unix//run/kajo-admin/admin.sock|0600".
	AdminListen string
	// InternalIssuer issues every certificate from Caddy's local CA instead
	// of ACME. Tests use it; production never sets it.
	InternalIssuer bool
}

type config struct {
	Admin admin `json:"admin"`
	Apps  apps  `json:"apps"`
}

type admin struct {
	Listen string      `json:"listen"`
	Config adminConfig `json:"config"`
}

type adminConfig struct {
	Persist bool `json:"persist"`
}

type apps struct {
	HTTP httpApp `json:"http"`
	TLS  *tlsApp `json:"tls,omitempty"`
}

type httpApp struct {
	Servers map[string]server `json:"servers"`
}

type server struct {
	Listen []string `json:"listen"`
	Routes []route  `json:"routes"`
}

type route struct {
	Match    []match   `json:"match,omitempty"`
	Handle   []handler `json:"handle"`
	Terminal bool      `json:"terminal,omitzero"`
}

type match struct {
	Host []string `json:"host"`
}

type handler struct {
	Handler    string     `json:"handler"`
	Upstreams  []upstream `json:"upstreams,omitempty"`
	StatusCode int        `json:"status_code,omitzero"`
}

type upstream struct {
	Dial string `json:"dial"`
}

type tlsApp struct {
	Automation automation `json:"automation"`
}

type automation struct {
	Policies []policy `json:"policies"`
}

type policy struct {
	Issuers []issuer `json:"issuers"`
}

type issuer struct {
	Module string `json:"module"`
}

// Render returns Caddy's JSON config: one HTTPS server on :443 with a route
// per host (sorted, so the output is stable), then a 404 for unknown hosts.
// Caddy's automatic HTTPS adds certificates and the :80 redirect.
func Render(routes []Route, opt RenderOptions) ([]byte, error) {
	if opt.AdminListen == "" {
		return nil, fmt.Errorf("caddy config: admin listen address is required")
	}
	sorted := slices.Clone(routes)
	slices.SortFunc(sorted, func(a, b Route) int { return cmp.Compare(a.Host, b.Host) })
	rs := make([]route, 0, len(sorted)+1)
	for i, r := range sorted {
		if r.Host == "" || r.Dial == "" {
			return nil, fmt.Errorf("caddy config: route %d has an empty host or upstream", i)
		}
		if i > 0 && sorted[i-1].Host == r.Host {
			return nil, fmt.Errorf("caddy config: host %s routed twice", r.Host)
		}
		rs = append(rs, route{
			Match:    []match{{Host: []string{r.Host}}},
			Handle:   []handler{{Handler: "reverse_proxy", Upstreams: []upstream{{Dial: r.Dial}}}},
			Terminal: true,
		})
	}
	rs = append(rs, route{Handle: []handler{{Handler: "static_response", StatusCode: 404}}})
	c := config{
		Admin: admin{Listen: opt.AdminListen, Config: adminConfig{Persist: true}},
		Apps:  apps{HTTP: httpApp{Servers: map[string]server{"kajo": {Listen: []string{":443"}, Routes: rs}}}},
	}
	if opt.InternalIssuer {
		c.Apps.TLS = &tlsApp{Automation: automation{Policies: []policy{{Issuers: []issuer{{Module: "internal"}}}}}}
	}
	out, err := json.Marshal(c, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("caddy config: %w", err)
	}
	return out, nil
}
