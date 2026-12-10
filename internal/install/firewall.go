package install

import (
	"bufio"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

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
