package deploy

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/visheshgubrani/kajo/internal/api"
)

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// publicIPv4 parses s and reports whether it is a public IPv4 address:
// not private, shared (CGNAT and Tailscale), loopback or link-local.
func publicIPv4(s string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	ip = ip.Unmap()
	ok := ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
	return ip, ok
}

// resolveHosts fills each service's Hosts: its domains, or the default
// sslip.io name built from the server's public IPv4 (C15).
func resolveHosts(m *api.Manifest, publicIP string) error {
	for _, name := range m.ServiceNames() {
		svc := m.Services[name]
		svc.Hosts = nil
		for _, d := range svc.Domains {
			svc.Hosts = append(svc.Hosts, api.Host{Name: d, Kind: api.RouteCustom})
		}
		if len(svc.Domains) == 0 {
			ip, ok := publicIPv4(publicIP)
			if !ok {
				shown := publicIP
				if shown == "" {
					shown = "unknown"
				}
				return api.Errorf(api.CodePublicIPUnknown,
					"service %s has no domains, and the server's address (%s) is not a public IPv4 for its sslip.io URL", name, shown).
					WithHint("pass --public-ip with the server's public IPv4, or add domains to the service in kajo.yaml")
			}
			host := name + "." + m.App + "." + strings.ReplaceAll(ip.String(), ".", "-") + ".sslip.io"
			svc.Hosts = []api.Host{{Name: host, Kind: api.RouteDefaultSslip}}
		}
		m.Services[name] = svc
	}
	return nil
}

// allHosts returns every routed host of m, sorted.
func allHosts(m api.Manifest) []string {
	var hosts []string
	for _, svc := range m.Services {
		for _, h := range svc.Hosts {
			hosts = append(hosts, h.Name)
		}
	}
	slices.Sort(hosts)
	return hosts
}
