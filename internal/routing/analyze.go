// Package routing compares selected NetBird networks with Linux routes.
// The comparison is advisory and never changes a route or an account.
package routing

import (
	"fmt"
	"net/netip"
)

// Finding reports one condition. Via is the kernel's answer for Probe only.
// A selected route can be installed on its interface but lose a policy lookup.
type Finding struct {
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	NetworkID      string `json:"network_id"`
	Interface      string `json:"interface"`
	Prefix         string `json:"prefix,omitempty"`
	OtherName      string `json:"other_name,omitempty"`
	OtherNetworkID string `json:"other_network_id,omitempty"`
	OtherInterface string `json:"other_interface,omitempty"`
	OtherPrefix    string `json:"other_prefix,omitempty"`
	Probe          string `json:"probe,omitempty"`
	Via            string `json:"via,omitempty"`
	LookupError    string `json:"lookup_error,omitempty"`
}

func (f Finding) String() string {
	label := fmt.Sprintf("%s %q (%s)", f.Name, f.NetworkID, f.Interface)
	var msg string
	switch f.Kind {
	case "unresolved":
		return label + " has no resolved IPs yet"
	case "missing":
		msg = label + " missing route " + f.Prefix
	case "exit_node":
		msg = label + " selected exit route " + f.Prefix
	case "lan_overlap":
		msg = fmt.Sprintf("%s %s overlaps local %s (%s)", label, f.Prefix, f.OtherPrefix, f.OtherInterface)
	case "overlap":
		msg = fmt.Sprintf("%s %s overlaps %s %q (%s) %s", label, f.Prefix, f.OtherName, f.OtherNetworkID, f.OtherInterface, f.OtherPrefix)
	default:
		msg = label + " " + f.Kind + " " + f.Prefix
	}
	if f.LookupError != "" {
		return fmt.Sprintf("%s | lookup of %s failed: %q", msg, f.Probe, f.LookupError)
	}
	if f.Via != "" {
		return fmt.Sprintf("%s | %s via %s", msg, f.Probe, f.Via)
	}
	return msg
}

func installedOn(installed map[route]bool, r route) bool {
	key := route{dev: r.dev, prefix: r.prefix}
	if installed[key] {
		return true
	}
	if r.prefix.Bits() != 0 {
		return false
	}
	// Legacy exit nodes preserve the original default by installing two /1s.
	key.prefix = netip.PrefixFrom(r.prefix.Addr(), 1)
	if !installed[key] {
		return false
	}
	if r.prefix.Addr().Is4() {
		key.prefix = netip.MustParsePrefix("128.0.0.0/1")
	} else {
		key.prefix = netip.MustParsePrefix("8000::/1")
	}
	return installed[key]
}

func sample(p netip.Prefix) string {
	if p.Bits() == 0 {
		// Avoid the unspecified address. Route lookups do not transmit packets.
		if p.Addr().Is4() {
			return "192.0.2.1"
		}
		return "2001:db8::1"
	}
	if p.Bits() < p.Addr().BitLen()-1 {
		return p.Addr().Next().String()
	}
	return p.Addr().String()
}

// Analyze accepts a combined IPv4/IPv6 "ip -j route show table all" array.
// Set family to "inet6" for an IPv6 "default" with no gateway or prefsrc.
// lookup returns the selected device for one destination. Pass nil to skip it.
func Analyze(sources []Source, routesJSON []byte, lookup func(string) (string, error)) ([]Finding, error) {
	managed := make(map[string]string)
	selectedPrefixes := make(map[route]bool)
	var advertised []route
	for _, src := range sources {
		if src.Name == "" || src.Interface == "" {
			return nil, fmt.Errorf("missing source name or interface")
		}
		if owner, duplicate := managed[src.Interface]; duplicate {
			return nil, fmt.Errorf("instances %q and %q share interface %q", owner, src.Name, src.Interface)
		}
		managed[src.Interface] = src.Name
		selectedRoutes, err := selected(src)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", src.Name, err)
		}
		advertised = append(advertised, selectedRoutes...)
		for _, r := range selectedRoutes {
			selectedPrefixes[route{dev: r.dev, prefix: r.prefix}] = true
		}
	}
	installed, connected, err := kernelRoutes(routesJSON)
	if err != nil {
		return nil, err
	}
	// Peer address ranges on the managed interfaces can also collide.
	// They are kernel routes, independent of selectable subnet resources.
	var local []route
	for _, r := range connected {
		if owner, ok := managed[r.dev]; ok {
			if !selectedPrefixes[r] {
				r.name, r.id = owner, "peer network"
				advertised = append(advertised, r)
			}
		} else {
			local = append(local, r)
		}
	}

	type result struct{ dev, failure string }
	cache := make(map[string]result)
	findings := []Finding{}
	add := func(kind string, r, other route) {
		f := Finding{Kind: kind, Name: r.name, NetworkID: r.id, Interface: r.dev}
		p := r.prefix
		if p.IsValid() {
			f.Prefix = p.String()
		}
		if other.prefix.IsValid() {
			f.OtherName, f.OtherNetworkID = other.name, other.id
			f.OtherInterface, f.OtherPrefix = other.dev, other.prefix.String()
			if other.prefix.Bits() > p.Bits() {
				p = other.prefix
			}
		}
		if lookup != nil && p.IsValid() {
			f.Probe = sample(p)
			res, ok := cache[f.Probe]
			if !ok {
				dev, err := lookup(f.Probe)
				switch {
				case err != nil:
					res.failure = err.Error()
				case dev == "":
					res.failure = "no egress device"
				default:
					res.dev = dev
				}
				cache[f.Probe] = res
			}
			f.Via, f.LookupError = res.dev, res.failure
		}
		findings = append(findings, f)
	}
	for i, r := range advertised {
		if !r.prefix.IsValid() {
			add("unresolved", r, route{})
			continue
		}
		if !installedOn(installed, r) {
			add("missing", r, route{})
		}
		isDefault := r.prefix.Bits() == 0
		if isDefault {
			add("exit_node", r, route{})
		} else {
			for _, l := range local {
				if r.prefix.Overlaps(l.prefix) {
					add("lan_overlap", r, l)
				}
			}
		}
		// A default is expected to cover every subnet. Compare it only with
		// another selected exit node of the same address family.
		for _, other := range advertised[i+1:] {
			if r.name != other.name && isDefault == (other.prefix.Bits() == 0) && r.prefix.Overlaps(other.prefix) {
				add("overlap", r, other)
			}
		}
	}
	return findings, nil
}
