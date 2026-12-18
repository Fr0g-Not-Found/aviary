package routing

import (
	"errors"
	"strings"
	"testing"
)

func src(name, dev, prefix string) Source {
	return Source{name, dev, "Available Networks:\n\n  - ID: Database / VLAN\n    Network: " + prefix + "\n    Status: Selected\n"}
}

func TestSamePrefixMissingFromOneDaemon(t *testing.T) {
	sources := []Source{src("work", "wt1", "10.2.0.0/16"), src("home", "wt2", "10.2.0.0/16")}
	calls := 0
	findings, err := Analyze(sources, []byte(`[{"dev":"wt2","dst":"10.2.0.0/16"}]`), func(dst string) (string, error) {
		calls++
		return "wt2", nil
	})
	if err != nil || calls != 1 || len(findings) != 2 {
		t.Fatalf("findings %v, calls %d, error %v", findings, calls, err)
	}
	missing, conflict := findings[0], findings[1]
	if missing.Kind != "missing" || missing.Interface != "wt1" || conflict.Kind != "overlap" ||
		conflict.OtherName != "home" || conflict.Probe != "10.2.0.1" || conflict.Via != "wt2" {
		t.Fatalf("unexpected diagnostics %+v", findings)
	}
}

func TestNarrowerPrefixIsSampledRegardlessOfOrder(t *testing.T) {
	sources := []Source{src("work", "wt1", "172.16.0.0/12"), src("home", "wt2", "172.20.0.0/24")}
	routes := []byte(`[{"dst":"172.16.0.0/12","dev":"wt1","table":"7120"},{"dst":"172.20.0.0/24","dev":"wt2"}]`)
	for range 2 {
		findings, err := Analyze(sources, routes, func(dst string) (string, error) {
			return "wt1", nil // kernel policy can beat specificity
		})
		if err != nil || len(findings) != 1 || findings[0].Kind != "overlap" ||
			!strings.Contains(findings[0].String(), "172.20.0.1 via wt1") {
			t.Fatalf("unexpected diagnostics %v, error %v", findings, err)
		}
		sources[0], sources[1] = sources[1], sources[0]
	}
}

func TestLocalAndDisabled(t *testing.T) {
	home := src("home", "wt2", "192.0.2.214/32")
	home.Networks += `
  - ID: Exit
    Network: 0.0.0.0/0, ::/0
    Status: Not Selected
`
	routes := []byte(`[
		{"dst":"192.0.2.214","dev":"wt2","table":7120},
		{"dst":"192.0.2.0/24","dev":"wlan0","protocol":"kernel","scope":"link"},
		{"dst":"192.0.2.0/24","dev":"bridge","scope":"link","flags":["linkdown"]},
		{"dst":"192.0.2.214","dev":"wlan0","type":"local","protocol":"kernel"},
		{"dst":"default","dev":"wlan0","gateway":"192.0.2.1"}
	]`)
	findings, err := Analyze([]Source{home}, routes, func(dst string) (string, error) {
		return "wlan0", nil
	})
	if err != nil || len(findings) != 1 || findings[0].Kind != "lan_overlap" ||
		findings[0].Probe != "192.0.2.214" || findings[0].OtherInterface != "wlan0" {
		t.Fatalf("unexpected diagnostics %v, error %v", findings, err)
	}
}

func TestDomainsAndLookupFailure(t *testing.T) {
	work := Source{"work", "wt1", `Available Networks:

  - ID: active domains
    Domains: example.com
    Status: Selected
    Resolved IPs:
      [www.example.com]: 203.0.113.3, 2001:db8::42
      [example.com]: 203.0.113.3

  - ID: on demand
    Domains: example.org
    Status: Selected
    Resolved IPs: -
`}
	routes := []byte(`[{"dst":"203.0.113.3","dev":"wt1"}]`)
	findings, err := Analyze([]Source{work}, routes, func(dst string) (string, error) {
		return "", errors.New("unreachable")
	})
	if err != nil || len(findings) != 2 || findings[0].Kind != "missing" ||
		findings[0].Prefix != "2001:db8::42/128" || findings[0].LookupError != "unreachable" ||
		findings[1].Kind != "unresolved" || findings[1].Probe != "" {
		t.Fatalf("unexpected diagnostics %v, error %v", findings, err)
	}
}

func TestExitNodeSplitRoutes(t *testing.T) {
	sources := []Source{src("work", "wt1", "0.0.0.0/0, ::/0"), src("home", "wt2", "10.0.0.0/24")}
	routes := []byte(`[
		{"dev":"wt1","dst":"0.0.0.0/1"},
		{"dev":"wt1","dst":"128.0.0.0/1"},
		{"dev":"wt1","dst":"default","family":"inet6"},
		{"dev":"wt2","dst":"10.0.0.0/24"}
	]`)
	findings, err := Analyze(sources, routes, nil)
	if err != nil || len(findings) != 2 || findings[0].Kind != "exit_node" || findings[1].Kind != "exit_node" {
		t.Fatalf("unexpected diagnostics %v, error %v", findings, err)
	}
}

func TestMalformedDataIsNotClean(t *testing.T) {
	work := src("work", "wt1", "10.0.0.0/24")
	for _, input := range []string{"", "invalid", "Available Networks:", strings.Replace(work.Networks, "Selected", "Maybe", 1), src("work", "wt1", "bogus").Networks} {
		if _, err := Analyze([]Source{{"test", "wt1", input}}, []byte("[]"), nil); err == nil {
			t.Errorf("accepted malformed networks %q", input)
		}
	}
	for _, input := range []string{"", "null", "{}", `[{"dev":"wt1","dst":"invalid"}]`} {
		if _, err := Analyze([]Source{work}, []byte(input), nil); err == nil {
			t.Errorf("accepted malformed routes %q", input)
		}
	}
	work.Networks = "No networks available.\n"
	if findings, err := Analyze([]Source{work}, []byte("[]"), nil); err != nil || len(findings) > 0 {
		t.Fatalf("expected empty result, got %v, error %v", findings, err)
	}
}

func TestPeerRangesAndNestedSameInstanceRoutes(t *testing.T) {
	sources := []Source{src("work", "wt1", "10.1.0.0/16"), {"home", "wt2", "No networks available."}}
	sources[0].Networks += "\n  - ID: Subset\n    Network: 10.1.2.0/24\n    Status: Selected\n"
	routes := []byte(`[
		{"dev":"wt1","dst":"10.1.0.0/16","scope":"link"},
		{"dev":"wt1","dst":"10.1.2.0/24"},
		{"dev":"wt1","dst":"100.100.0.0/16","protocol":"kernel"},
		{"dev":"wt2","dst":"100.100.0.0/16","protocol":"kernel"}
	]`)
	findings, err := Analyze(sources, routes, nil)
	if err != nil || len(findings) != 1 || findings[0].Kind != "overlap" || findings[0].Prefix != "100.100.0.0/16" {
		t.Fatalf("unexpected diagnostics %v, error %v", findings, err)
	}
}
