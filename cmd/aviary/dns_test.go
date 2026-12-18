package main

import (
	"encoding/json"
	"strings"
	"testing"

	"aviary/internal/netbird"
)

func TestDNSResolverFiles(t *testing.T) {
	n := networkDNS("lab", "avi1", netbird.Status{IP: "100.64.1.5/16", FQDN: "host.lab.test"})
	for _, tc := range []struct {
		conf, nss, want string
		resolved        bool
	}{
		{"nameserver 100.64.1.5 # tunnel", "", "", false},
		{"nameserver 192.0.2.1", "hosts: files dns # resolve", "dns_missing", false},
		{"nameserver 127.0.0.1", "hosts: files dns resolve", "dns_unverified", false},
		{"nameserver ::1", "", "dns_unverified", false},
		{"nameserver 127.0.0.53", "", "dns_unverified", true},
		{"nameserver 192.0.2.1", "hosts: files resolve [!UNAVAIL=return] dns", "dns_unverified", true},
		{"# no resolver", "", "dns_unverified", false},
	} {
		r := resolverFiles(tc.conf, tc.nss)
		kind, _ := r.check(n)
		if kind != tc.want || r.resolved != tc.resolved {
			t.Errorf("%q %q: got %v / %s", tc.conf, tc.nss, r, kind)
		}
	}
}

func TestDNSLinkSettings(t *testing.T) {
	n := networkDNS("lab", "avi1", netbird.Status{FQDN: "host.dev.lab.test."})
	for _, tc := range []struct{ link, want string }{
		{`{}`, "dns_missing"},
		{`{"servers":[{}],"searchDomains":[{"name":"anotherlab.test"}]}`, "dns_missing"},
		{`{"servers":[{}],"searchDomains":[{"name":"~LAB.test."}]}`, ""},
		{`{"servers":[{}],"searchDomains":[{"name":"."}]}`, ""},
	} {
		var l dnsLink
		if err := json.Unmarshal([]byte(tc.link), &l); err != nil {
			t.Fatal(err)
		}
		r := resolver{resolved: true, links: map[string]dnsLink{"avi1": l}}
		if kind, _ := r.check(n); kind != tc.want {
			t.Errorf("%s: %q", tc.link, kind)
		}
	}
}

func TestDNSDomains(t *testing.T) {
	first := networkDNS("lab", "avi1", netbird.Status{FQDN: "A.EXAMPLE.test.", IP: "100.64.1.5", DNS: []netbird.DNSGroup{
		{Enabled: true, Domains: []string{"example.test", "~Shared.example", "shared.example.", "10.in-addr.arpa", "IP6.ARPA."}},
		{Enabled: false, Domains: []string{"unused.test"}}, {Enabled: true},
	}})
	if first.peerDomain != "example.test" {
		t.Fatal(first)
	}
	for _, tc := range []struct {
		domain   string
		expected int
	}{
		{"example.test", 1}, {"child.example.test", 1}, {"test", 1}, {"notexample.test", 0}, {"unused.test", 0},
		{"shared.example", 1}, {"10.in-addr.arpa", 0}, {"IP6.ARPA.", 0}, {".", 1}, {"bad\n.test", 0},
	} {
		other := networkDNS("studio", "avi2", netbird.Status{IP: "100.64.1.6", DNS: []netbird.DNSGroup{{Enabled: true, Domains: []string{tc.domain}}}})
		r := resolver{servers: []string{first.ip, other.ip}}
		got := dnsFindings([]dnsNetwork{first, other}, r)
		if len(got) != tc.expected {
			t.Errorf("%q: %#v", tc.domain, got)
			continue
		}
		for _, f := range got {
			if f.Kind != "dns_overlap" || f.Domain == "" || f.OtherName == f.Name || !strings.Contains(f.Message, "lab") || !strings.Contains(f.Message, "studio") {
				t.Errorf("bad overlap: %+v", f)
			}
		}
	}
}

func TestDNSPerLinkOverlap(t *testing.T) {
	var link dnsLink
	if err := json.Unmarshal([]byte(`{"servers":[{}],"searchDomains":[{"name":"~shared.test"},{"name":"shared.test."},{"name":"ip6.arpa"}]}`), &link); err != nil {
		t.Fatal(err)
	}
	r := resolver{resolved: true, links: map[string]dnsLink{"avi1": link, "avi2": link}}
	ns := []dnsNetwork{{name: "lab", iface: "avi1"}, {name: "studio", iface: "avi2"}}
	if got := dnsFindings(ns[:1], r); len(got) != 0 {
		t.Fatal(got)
	}
	got := dnsFindings(ns, r)
	if len(got) != 1 || got[0].Domain != "shared.test" || got[0].OtherName != "studio" {
		t.Fatal(got)
	}
}
