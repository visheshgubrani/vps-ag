package install

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/docker"
)

// Install defaults.
const (
	DefaultAPIPort     = 7443
	DefaultNetworkPool = "10.213.0.0/16"
	minDockerMajor     = 25
	lowMemory          = 2 << 30
)

// Supported releases: the lowest version per distribution (C3).
var supportedOS = map[string]float64{"ubuntu": 22.04, "debian": 12}

// Firewall kinds.
const (
	fwUFW      = "ufw"
	fwIPTables = "iptables"
	fwNFT      = "nftables"
)

// Report is what preflight found. It changes nothing.
type Report struct {
	OSID, OSVersion, Codename string
	Arch                      string // dpkg name: amd64, arm64
	DockerVersion             string // empty when Docker is missing
	MemoryBytes, SwapBytes    int64
	Reinstall                 bool
	Findings                  []api.Finding
	Warnings                  []string
	// Firewall is the firewall that blocks Ports, when one does.
	Firewall     string
	BlockedPorts []int
	nftChain     []string // family, table, chain of a blocking nft chain
}

// Err returns the findings as one error, or nil.
func (r Report) Err() error {
	if len(r.Findings) == 0 {
		return nil
	}
	msg := "preflight found a problem; nothing was changed"
	if len(r.Findings) > 1 {
		msg = fmt.Sprintf("preflight found %d problems; nothing was changed", len(r.Findings))
	}
	return &api.Error{Code: r.Findings[0].Code, Message: msg, Findings: r.Findings}
}

func (r *Report) find(code api.Code, format string, args ...any) {
	r.Findings = append(r.Findings, api.Finding{Code: code, Message: fmt.Sprintf(format, args...)})
}

// Preflight checks the machine before any change (C3, C4). It only reads.
func Preflight(ctx context.Context, opt Options) (Report, error) {
	opt = opt.withDefaults()
	h := opt.Host
	var r Report
	if _, err := os.Stat(opt.path(stateDir, "state.db")); err == nil {
		r.Reinstall = true
	}
	r.checkOS(ctx, opt)
	if err := r.checkMemory(opt); err != nil {
		return r, err
	}
	dockerUp := r.checkDocker(ctx, h)
	ports := []int{80, 443, opt.Port}
	r.checkPorts(ctx, h, ports, dockerUp)
	if err := r.checkRoutes(ctx, h, opt.Pool, dockerUp); err != nil {
		return r, err
	}
	r.checkFirewall(ctx, h, ports, opt.OpenPorts)
	if dockerUp {
		if out, err := h.Run(ctx, "docker", "ps", "-q"); err == nil {
			if n := len(strings.Fields(out)); n > 0 && !r.Reinstall {
				r.Warnings = append(r.Warnings, fmt.Sprintf("%d containers are already running; kajo leaves them alone", n))
			}
		}
	}
	return r, nil
}

func (r *Report) checkOS(ctx context.Context, opt Options) {
	rel, err := readKeyValues(opt.path("etc/os-release"))
	if err != nil {
		r.find(api.CodeUnsupportedOS, "cannot read /etc/os-release: kajo supports Ubuntu 22.04+ and Debian 12+")
		return
	}
	r.OSID, r.OSVersion, r.Codename = rel["ID"], rel["VERSION_ID"], rel["VERSION_CODENAME"]
	minVer, ok := supportedOS[r.OSID]
	ver, err := strconv.ParseFloat(r.OSVersion, 64)
	if !ok || err != nil || ver < minVer {
		r.find(api.CodeUnsupportedOS, "%s is not supported: kajo supports Ubuntu 22.04+ and Debian 12+", cmpOr(rel["PRETTY_NAME"], r.OSID+" "+r.OSVersion))
	}
	out, err := opt.Host.Run(ctx, "uname", "-m")
	switch m := strings.TrimSpace(out); {
	case err != nil:
		r.find(api.CodeUnsupportedOS, "cannot read the machine architecture: %v", err)
	case m == "x86_64":
		r.Arch = "amd64"
	case m == "aarch64" || m == "arm64":
		r.Arch = "arm64"
	default:
		r.find(api.CodeUnsupportedOS, "architecture %s is not supported: kajo runs on x86_64 and aarch64", m)
	}
}

func (r *Report) checkMemory(opt Options) error {
	mem, err := readKeyValues(opt.path("proc/meminfo"))
	if err != nil {
		return fmt.Errorf("read /proc/meminfo: %w", err)
	}
	r.MemoryBytes, r.SwapBytes = kB(mem["MemTotal"]), kB(mem["SwapTotal"])
	if r.MemoryBytes < lowMemory && r.SwapBytes == 0 && opt.Swap == 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("this server has %d MB of RAM and no swap: heavy builds may fail; rerun with --swap 2G to add a swap file", r.MemoryBytes>>20))
	}
	return nil
}

// kB parses a /proc/meminfo value such as "2013548 kB".
func kB(v string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
	return n << 10
}

// checkDocker reports whether a Docker daemon answers. Missing Docker is
// fine: install adds it (C5).
func (r *Report) checkDocker(ctx context.Context, h Host) bool {
	out, err := h.Run(ctx, "docker", "version", "--format", "{{.Server.Version}}")
	if errors.Is(err, ErrNoCommand) {
		return false
	}
	if err != nil {
		r.find(api.CodeDockerUnavailable, "Docker is installed but its daemon doesn't answer (%v); kajo never reconfigures an existing Docker, so start it: systemctl start docker", err)
		return false
	}
	r.DockerVersion = strings.TrimSpace(out)
	major, _, _ := strings.Cut(r.DockerVersion, ".")
	if n, err := strconv.Atoi(major); err != nil || n < minDockerMajor {
		r.find(api.CodeDockerTooOld, "Docker %s is older than %d; kajo never upgrades an existing Docker, so upgrade it first", r.DockerVersion, minDockerMajor)
	}
	if _, err := h.Run(ctx, "docker", "buildx", "version"); err != nil {
		r.find(api.CodeDockerUnavailable, "Docker has no buildx plugin, which builds need; install the docker-buildx-plugin package")
	}
	return true
}

var ssUsers = regexp.MustCompile(`\("([^"]+)",pid=(\d+)`)

// checkPorts finds listeners on 80, 443 and the API port. kajo's own Caddy
// and daemon are fine: that's a re-install (C6).
func (r *Report) checkPorts(ctx context.Context, h Host, ports []int, dockerUp bool) {
	holders := map[int][]string{}
	out, err := h.Run(ctx, "ss", "-Hltnp")
	if err != nil {
		r.Warnings = append(r.Warnings, fmt.Sprintf("cannot list listening ports (%v); ports 80 and 443 were not checked", err))
	}
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		_, p, ok := cutLast(f[3], ":")
		port, err := strconv.Atoi(p)
		if !ok || err != nil || !slices.Contains(ports, port) {
			continue
		}
		for _, m := range ssUsers.FindAllStringSubmatch(line, -1) {
			if m[1] == "docker-proxy" || (m[1] == "kajo" && port == ports[2]) {
				continue // a container's port: checked below; kajo's daemon
			}
			holders[port] = appendNew(holders[port], m[1]+" (pid "+m[2]+")")
		}
		if !strings.Contains(line, "users:") {
			holders[port] = appendNew(holders[port], "an unknown process")
		}
	}
	if dockerUp {
		for _, port := range ports[:2] {
			out, err := h.Run(ctx, "docker", "ps", "--filter", "publish="+strconv.Itoa(port), "--format", "{{.Names}}")
			if err != nil {
				continue
			}
			for name := range strings.FieldsSeq(out) {
				if name != caddy.ContainerName {
					holders[port] = appendNew(holders[port], "container "+name)
				}
			}
		}
	}
	for _, port := range ports {
		if hs := holders[port]; len(hs) > 0 {
			r.find(api.CodePortsBusy, "port %d is in use by %s; kajo needs it free", port, strings.Join(hs, ", "))
		}
	}
}

// checkRoutes finds host routes that overlap kajo's network pool. Routes of
// kajo's own app networks are fine (C3, D021).
func (r *Report) checkRoutes(ctx context.Context, h Host, pool netip.Prefix, dockerUp bool) error {
	out, err := h.Run(ctx, "ip", "-4", "route", "show")
	if err != nil {
		return fmt.Errorf("list routes: %w", err)
	}
	own := map[netip.Prefix]bool{}
	if dockerUp {
		ids, err := h.Run(ctx, "docker", "network", "ls", "-q", "--filter", "label="+docker.LabelManaged+"=true")
		if err == nil && strings.TrimSpace(ids) != "" {
			args := append([]string{"network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}"}, strings.Fields(ids)...)
			subnets, _ := h.Run(ctx, "docker", args...)
			for s := range strings.FieldsSeq(subnets) {
				if p, err := netip.ParsePrefix(s); err == nil {
					own[p.Masked()] = true
				}
			}
		}
	}
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "default" {
			continue
		}
		dst := f[0]
		if !strings.Contains(dst, "/") {
			dst += "/32"
		}
		p, err := netip.ParsePrefix(dst)
		if err != nil || own[p.Masked()] || !p.Overlaps(pool) {
			continue
		}
		dev := ""
		if i := slices.Index(f, "dev"); i >= 0 && i+1 < len(f) {
			dev = " via " + f[i+1]
		}
		r.find(api.CodeSubnetConflict, "host route %s%s overlaps kajo's network pool %s", p, dev, pool)
	}
	return nil
}

// checkFirewall finds a host firewall that would drop 80, 443 or the API
// port. --open-ports lets install add allow rules instead.
func (r *Report) checkFirewall(ctx context.Context, h Host, ports []int, open bool) {
	if out, err := h.Run(ctx, "ufw", "status"); err == nil && strings.HasPrefix(strings.TrimSpace(out), "Status: active") {
		r.blocked(fwUFW, ufwBlocked(out, ports), open)
		return
	}
	if out, err := h.Run(ctx, "iptables", "-S", "INPUT"); err == nil {
		if b := iptablesBlocked(out, ports); len(b) > 0 {
			r.blocked(fwIPTables, b, open)
			return
		}
	}
	if out, err := h.Run(ctx, "nft", "list", "ruleset"); err == nil {
		chain, b := nftBlocked(out, ports)
		r.nftChain = chain
		r.blocked(fwNFT, b, open)
	}
}

func (r *Report) blocked(kind string, ports []int, open bool) {
	if len(ports) == 0 {
		return
	}
	r.Firewall, r.BlockedPorts = kind, ports
	if open {
		return
	}
	r.find(api.CodeFirewallBlocks, "the host firewall (%s) blocks port %s; rerun with --open-ports to add allow rules, or open them yourself", kind, joinInts(ports))
}

// ufwBlocked returns the ports no ALLOW rule of an active ufw admits.
func ufwBlocked(status string, ports []int) []int {
	var out []int
	for _, p := range ports {
		allowed := false
		for line := range strings.Lines(status) {
			f := strings.Fields(line)
			if len(f) >= 2 && slices.Contains(f[1:min(3, len(f))], "ALLOW") && portSpecHas(strings.TrimSuffix(f[0], "/tcp"), p) {
				allowed = true
				break
			}
		}
		if !allowed {
			out = append(out, p)
		}
	}
	return out
}

// iptablesBlocked returns the ports an INPUT chain that drops by default
// has no ACCEPT rule for. Rule order is not modelled: any accept counts.
func iptablesBlocked(rules string, ports []int) []int {
	drops := false
	var accepts []string
	for line := range strings.Lines(rules) {
		line = strings.TrimSpace(line)
		switch {
		case line == "-P INPUT DROP":
			drops = true
		case line == "-A INPUT -j DROP" || strings.HasPrefix(line, "-A INPUT -j REJECT"):
			drops = true
		case strings.HasPrefix(line, "-A INPUT") && strings.HasSuffix(line, "-j ACCEPT"):
			accepts = append(accepts, line)
		}
	}
	if !drops {
		return nil
	}
	var out []int
	for _, p := range ports {
		if !slices.ContainsFunc(accepts, func(rule string) bool { return ruleAdmits(rule, p) }) {
			out = append(out, p)
		}
	}
	return out
}

func ruleAdmits(rule string, port int) bool {
	f := strings.Fields(rule)
	for i, w := range f {
		if (w == "--dport" || w == "--dports") && i+1 < len(f) && portSpecHas(f[i+1], port) {
			return true
		}
	}
	return false
}

// nftBlocked finds an input chain with policy drop and returns it and the
// ports it doesn't accept. Tables iptables-nft manages ("ip filter") were
// already read through iptables.
func nftBlocked(ruleset string, ports []int) ([]string, []int) {
	var family, table, chain string
	var body []string
	var found []string
	var result []int
	flush := func() {
		if chain == "" || found != nil {
			return
		}
		joined := strings.Join(body, "\n")
		if !strings.Contains(joined, "hook input") || !strings.Contains(joined, "policy drop") {
			return
		}
		if (family == "ip" || family == "ip6") && table == "filter" {
			return
		}
		var b []int
		for _, p := range ports {
			if !nftAccepts(body, p) {
				b = append(b, p)
			}
		}
		if len(b) > 0 {
			found, result = []string{family, table, chain}, b
		}
	}
	sc := bufio.NewScanner(strings.NewReader(ruleset))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) >= 3 && f[0] == "table":
			flush()
			family, table, chain, body = f[1], f[2], "", nil
		case len(f) >= 2 && f[0] == "chain":
			flush()
			chain, body = f[1], nil
		default:
			body = append(body, sc.Text())
		}
	}
	flush()
	return found, result
}

var nftDport = regexp.MustCompile(`tcp dport (\{[^}]*\}|\S+).*\baccept\b`)

func nftAccepts(lines []string, port int) bool {
	for _, l := range lines {
		m := nftDport.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		set := strings.NewReplacer("{", "", "}", "", " ", "").Replace(m[1])
		if portSpecHas(strings.ReplaceAll(set, "-", ":"), port) {
			return true
		}
	}
	return false
}

// portSpecHas reports whether a spec like "80", "80,443" or "7000:8000"
// includes port.
func portSpecHas(spec string, port int) bool {
	for part := range strings.SplitSeq(spec, ",") {
		lo, hi, isRange := strings.Cut(part, ":")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		if port >= a && port <= b {
			return true
		}
	}
	return false
}

// readKeyValues reads KEY=value or "Key: value" lines.
func readKeyValues(path string) (map[string]string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // a fixed system file under the install root
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for line := range strings.Lines(string(b)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			k, v, ok = strings.Cut(line, ":")
		}
		if ok {
			out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return out, nil
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

func appendNew(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
