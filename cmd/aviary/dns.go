package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"aviary/internal/netbird"
)

// Inspect configuration only. A lookup through a misconfigured resolver could
// disclose a private hostname to a public DNS server.
type dnsLink struct {
	Name    string            `json:"ifname"`
	Servers []json.RawMessage `json:"servers"`
	Domains []struct {
		Name string `json:"name"`
	} `json:"searchDomains"`
}

type resolver struct {
	servers  []string
	resolved bool
	links    map[string]dnsLink
}

func resolverFiles(conf, nss string) resolver {
	var r resolver
	for _, line := range strings.Split(conf, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		if ip, err := netip.ParseAddr(f[1]); err == nil {
			r.servers = append(r.servers, ip.String())
			if ip.String() == "127.0.0.53" || ip.String() == "127.0.0.54" {
				r.resolved = true
			}
		}
	}
	for _, line := range strings.Split(nss, "\n") {
		line, _, _ = strings.Cut(line, "#")
		key, value, _ := strings.Cut(line, ":")
		if strings.TrimSpace(key) == "hosts" {
			for _, service := range strings.Fields(value) {
				if service == "resolve" {
					r.resolved = true
					break
				}
				if service == "dns" {
					break
				}
			}
		}
	}
	return r
}

// Older resolvectl versions may lack JSON output. Missing evidence is not
// evidence of a missing per-interface resolver.
func hostResolver(ctx context.Context) resolver {
	conf, _ := os.ReadFile("/etc/resolv.conf")
	nss, _ := os.ReadFile("/etc/nsswitch.conf")
	r := resolverFiles(string(conf), string(nss))
	if !r.resolved {
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	links := map[string]dnsLink{}
	for _, what := range []string{"dns", "domain"} {
		raw, err := exec.CommandContext(ctx, "/usr/bin/resolvectl", "--json=short", what).Output()
		var entries []dnsLink
		if err != nil || json.Unmarshal(raw, &entries) != nil || entries == nil {
			return r
		}
		for _, entry := range entries {
			if entry.Name == "" {
				continue
			}
			link := links[entry.Name]
			if what == "dns" {
				link.Servers = entry.Servers
			} else {
				link.Domains = entry.Domains
			}
			links[entry.Name] = link
		}
	}
	r.links = links
	return r
}

type dnsNetwork struct {
	name, iface, ip, peerDomain string
	domains                     []string
}

func dnsDomain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "~")
	if s == "." {
		return s
	}
	s = strings.TrimSuffix(s, ".")
	if len(s) > 253 || strings.ContainsAny(s, " \t\n\r/") || strings.Contains(s, "..") || strings.HasPrefix(s, ".") {
		return ""
	}
	if s == "in-addr.arpa" || s == "ip6.arpa" || strings.HasSuffix(s, ".in-addr.arpa") || strings.HasSuffix(s, ".ip6.arpa") {
		return ""
	}
	return s
}

func networkDNS(name, iface string, status netbird.Status) dnsNetwork {
	n := dnsNetwork{name: name, iface: iface, ip: strings.SplitN(status.IP, "/", 2)[0]}
	_, n.peerDomain, _ = strings.Cut(dnsDomain(status.FQDN), ".")
	if n.peerDomain != "" {
		n.domains = append(n.domains, n.peerDomain)
	}
	for _, group := range status.DNS {
		if !group.Enabled {
			continue
		}
		if len(group.Domains) == 0 {
			n.domains = append(n.domains, ".")
		}
		for _, s := range group.Domains {
			if d := dnsDomain(s); d != "" {
				n.domains = append(n.domains, d)
			}
		}
	}
	return n
}

type dnsFinding struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Interface   string `json:"interface,omitempty"`
	Domain      string `json:"domain,omitempty"`
	OtherName   string `json:"other_name,omitempty"`
	OtherDomain string `json:"other_domain,omitempty"`
	Message     string `json:"message"`
}

func (f dnsFinding) String() string { return f.Message }

func (r resolver) check(n dnsNetwork) (string, string) {
	if r.resolved && r.links != nil && n.iface != "" {
		l := r.links[n.iface]
		if len(l.Servers) == 0 {
			return "dns_missing", fmt.Sprintf("No DNS server on %s. Check NetBird DNS settings and permission to update systemd-resolved.", n.iface)
		}
		if n.peerDomain != "" {
			for _, d := range l.Domains {
				domain := dnsDomain(d.Name)
				if domain == "." || domain == n.peerDomain || strings.HasSuffix(n.peerDomain, "."+domain) {
					return "", ""
				}
			}
			return "dns_missing", fmt.Sprintf("No DNS route for %s on %s. Check the link’s DNS domains.", n.peerDomain, n.iface)
		}
		return "", ""
	}
	local := false
	for _, address := range r.servers {
		if address == n.ip {
			return "", ""
		}
		if ip, err := netip.ParseAddr(address); err == nil && ip.IsLoopback() {
			local = true
		}
	}
	if r.resolved {
		return "dns_unverified", "Could not inspect per-interface DNS. Check the DNS servers and domains for this VPN."
	}
	if local {
		return "dns_unverified", "A local resolver is in use. Check that it forwards private names to NetBird."
	}
	if len(r.servers) == 0 {
		return "dns_unverified", "No readable nameserver configuration. Check how this system resolves private names."
	}
	return "dns_missing", "No direct NetBird DNS entry. Check that the configured resolver forwards private names to this VPN."
}

func dnsFindings(networks []dnsNetwork, r resolver) []dnsFinding {
	var result []dnsFinding
	owners := map[string][]string{}
	for _, n := range networks {
		if kind, reason := r.check(n); kind != "" {
			result = append(result, dnsFinding{Kind: kind, Name: n.name, Interface: n.iface, Domain: n.peerDomain, Message: n.name + " — " + reason})
		}
		unique := map[string]bool{}
		for _, domain := range n.domains {
			unique[domain] = true
		}
		for _, d := range r.links[n.iface].Domains {
			if domain := dnsDomain(d.Name); domain != "" {
				unique[domain] = true
			}
		}
		for domain := range unique {
			owners[domain] = append(owners[domain], n.name)
		}
	}
	// Check whole labels, not string prefixes. A more specific domain wins
	// under resolved, while identical domains can send queries to both links.
	var domains []string
	for domain := range owners {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	for _, domain := range domains {
		for other := domain; other != ""; {
			for i, name := range owners[domain] {
				for j, peer := range owners[other] {
					if name == peer || (domain == other && j <= i) {
						continue
					}
					result = append(result, domainOverlap(name, domain, peer, other))
				}
			}
			// A default route and a private suffix are a normal split DNS setup.
			_, other, _ = strings.Cut(other, ".")
		}
	}
	return result
}

func domainOverlap(name, domain, peer, other string) dnsFinding {
	f := dnsFinding{Kind: "dns_overlap", Name: name, Domain: domain, OtherName: peer, OtherDomain: other}
	switch {
	case domain == ".":
		f.Message = fmt.Sprintf("%s and %s both advertise default DNS servers.", name, peer)
	case domain == other:
		f.Message = fmt.Sprintf("%s and %s share %s. Queries may reach both networks.", name, peer, domain)
	default:
		f.Message = fmt.Sprintf("%s uses %s, a subdomain of %s on %s. Check which network should answer.", name, domain, other, peer)
	}
	return f
}
