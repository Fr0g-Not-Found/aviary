package routing

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Source is a snapshot from one NetBird daemon. Networks contains the
// unmodified output of "netbird networks list" for that daemon.
type Source struct {
	Name      string
	Interface string
	Networks  string
}

type route struct {
	name, dev, id string
	prefix        netip.Prefix
}

func prefix(value string) (netip.Prefix, error) {
	value = strings.TrimSpace(value)
	if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	p, err := netip.ParsePrefix(value)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid network address %q", value)
	}
	return p.Masked(), nil
}

func selected(src Source) ([]route, error) {
	text := strings.TrimSpace(src.Networks)
	if text == "No networks available." {
		return nil, nil
	}
	if !strings.HasPrefix(text, "Available Networks:") {
		return nil, fmt.Errorf("unexpected networks list output")
	}
	var records []route
	var id, status, network, domains string
	var resolved []string
	finish := func() error {
		if id == "" || (network == "") == (domains == "") {
			return fmt.Errorf("malformed network record %q", id)
		}
		if status == "Not Selected" {
			return nil
		}
		if status != "Selected" {
			return fmt.Errorf("unrecognized status %q for %q", status, id)
		}
		if network != "" {
			resolved = []string{network}
		}
		seen := make(map[netip.Prefix]bool)
		for _, line := range resolved {
			for _, raw := range strings.Split(line, ",") {
				p, err := prefix(raw)
				if err != nil {
					return fmt.Errorf("network %q: %w", id, err)
				}
				if !seen[p] {
					records = append(records, route{src.Name, src.Interface, id, p})
					seen[p] = true
				}
			}
		}
		if len(seen) == 0 {
			// An on-demand domain can legitimately have no IP addresses yet.
			records = append(records, route{name: src.Name, dev: src.Interface, id: id})
		}
		return nil
	}
	for _, line := range strings.Split(strings.TrimPrefix(text, "Available Networks:"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		if !found {
			return nil, fmt.Errorf("malformed networks list line %q", line)
		}
		switch key {
		case "- ID":
			if id != "" {
				if err := finish(); err != nil {
					return nil, err
				}
			}
			id, network, domains, status, resolved = value, "", "", "", nil
		case "Network":
			network = value
		case "Domains":
			domains = value
		case "Status":
			status = value
		case "Resolved IPs":
			if value != "" && value != "-" {
				resolved = append(resolved, value)
			}
		default:
			if strings.HasPrefix(key, "[") && strings.HasSuffix(key, "]") && value != "" && value != "-" {
				resolved = append(resolved, value)
			}
		}
	}
	if err := finish(); err != nil {
		return nil, err
	}
	return records, nil
}

type kernelEntry struct {
	Dst, Dev, Protocol, Scope, Type, Family, Gateway, PrefSrc string
	Flags                                                     []string
}

func kernelRoutes(data []byte) (map[route]bool, []route, error) {
	var entries []kernelEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, nil, fmt.Errorf("decode ip route JSON: %w", err)
	}
	if entries == nil {
		return nil, nil, fmt.Errorf("expected a JSON array of routes")
	}
	installed := make(map[route]bool)
	var connected []route
	for _, entry := range entries {
		if entry.Dev == "" || entry.Dev == "lo" || (entry.Type != "" && entry.Type != "unicast") ||
			slices.Contains(entry.Flags, "linkdown") || slices.Contains(entry.Flags, "dead") {
			continue
		}
		dst := entry.Dst
		if dst == "default" {
			if entry.Family == "inet6" || strings.Contains(entry.Gateway+entry.PrefSrc, ":") {
				dst = "::/0"
			} else {
				dst = "0.0.0.0/0"
			}
		}
		p, err := prefix(dst)
		if err != nil {
			return nil, nil, fmt.Errorf("route on %q: %w", entry.Dev, err)
		}
		r := route{dev: entry.Dev, prefix: p}
		if installed[r] {
			continue
		}
		installed[r] = true
		if entry.Gateway == "" && (entry.Scope == "link" || entry.Protocol == "kernel") &&
			p.Bits() > 0 && !p.Addr().IsLinkLocalUnicast() && !p.Addr().IsMulticast() {
			connected = append(connected, r)
		}
	}
	return installed, connected, nil
}
