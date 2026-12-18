package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"time"

	"aviary/internal/instance"
	"aviary/internal/netbird"
	"aviary/internal/routing"
)

var ipBinary = "/usr/bin/ip"

func ip(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	program := ipBinary
	args = append([]string{"-j"}, args...)
	if os.Getenv("AVIARY_MANAGED_ACCOUNT") != "" {
		// A routing lookup needs no capabilities from the daemon's service.
		program = "/usr/bin/setpriv"
		args = append([]string{"--ambient-caps=-all", "--inh-caps=-all", "--", ipBinary}, args...)
	}
	out, err := exec.CommandContext(ctx, program, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("ip %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func guardTable(ctx context.Context) error {
	for _, family := range []string{"-4", "-6"} {
		for _, args := range [][]string{{family, "rule", "show"}, {family, "route", "show", "table", "all"}} {
			raw, err := ip(ctx, append([]string{"-N"}, args...)...)
			if err != nil {
				return err
			}
			var entries []struct {
				Table any `json:"table"`
			}
			if err := json.Unmarshal(raw, &entries); err != nil {
				return err
			}
			for _, row := range entries {
				switch fmt.Sprint(row.Table) {
				case "7120", "netbird":
					return errors.New("NetBird table 7120 already in use. Refusing to start another advanced session")
				}
			}
		}
	}
	return nil
}

func routes(ctx context.Context, sources []routing.Source) ([]routing.Finding, error) {
	var both []map[string]any
	for _, family := range []string{"-4", "-6"} {
		raw, err := ip(ctx, family, "route", "show", "table", "all")
		if err != nil {
			return nil, err
		}
		var entries []map[string]any
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, err
		}
		for _, row := range entries {
			if family == "-4" {
				row["family"] = "inet"
			} else {
				row["family"] = "inet6"
			}
			both = append(both, row)
		}
	}
	raw, err := json.Marshal(both)
	if err != nil {
		return nil, err
	}
	return routing.Analyze(sources, raw, func(addr string) (string, error) {
		if _, err := netip.ParseAddr(addr); err != nil {
			return "", err
		}
		raw, err := ip(ctx, "route", "get", addr)
		if err != nil {
			return "", err
		}
		var rows []struct {
			Dev string `json:"dev"`
		}
		if err := json.Unmarshal(raw, &rows); err != nil {
			return "", err
		}
		if len(rows) == 0 || rows[0].Dev == "" {
			return "", errors.New("no outgoing interface")
		}
		return rows[0].Dev, nil
	})
}

func observe(spec string) (target, error) {
	name, path, ok := strings.Cut(spec, "=")
	if !ok || !instance.ValidName(name) {
		return target{}, errors.New("expected --observe name=/absolute/path.sock")
	}
	client, err := netbird.Observe(path)
	if err != nil {
		return target{}, err
	}
	return target{name: name, client: client}, nil
}

type row struct {
	Name      string         `json:"name"`
	State     string         `json:"state"`
	Interface string         `json:"interface"`
	IP        string         `json:"ip"`
	Connected bool           `json:"connected"`
	PeerCount int            `json:"peer_count"`
	Mode      string         `json:"routing_mode"`
	Error     string         `json:"error,omitempty"`
	Peers     []netbird.Peer `json:"peers,omitempty"`
	Networks  string         `json:"networks,omitempty"`
}

func read(ctx context.Context, store instance.Store, op string, args []string) error {
	var targets []target
	modes := map[string]string{}
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	js := f.Bool("json", false, "print JSON")
	f.Func("observe", "inspect a running daemon, name=/absolute/path.sock", func(s string) error {
		t, err := observe(s)
		if err != nil {
			return err
		}
		if modes[t.name] != "" {
			return errors.New("duplicate observed name")
		}
		modes[t.name] = "external"
		targets = append(targets, t)
		return nil
	})
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 1 {
		return fmt.Errorf("usage: aviary %s [--json] [NAME]", op)
	}
	if len(targets) == 0 {
		all, err := store.List()
		if err != nil {
			return err
		}
		for _, c := range all {
			t := managed(store, c)
			targets = append(targets, t)
			modes[t.name] = "advanced"
			if c.Legacy {
				modes[t.name] = "legacy"
			}
		}
	}
	rows := []row{}
	var sources []routing.Source
	var networksDNS []dnsNetwork
	issues := false
	for _, t := range targets {
		if f.NArg() == 1 && t.name != f.Arg(0) {
			continue
		}
		r := row{Name: t.name, Mode: modes[t.name], Interface: t.iface}
		_, err := os.Lstat(strings.TrimPrefix(t.client.Address, "unix://"))
		if errors.Is(err, os.ErrNotExist) {
			r.State = "Stopped"
		} else {
			s, err := t.client.Status(ctx)
			if err != nil {
				r.State = "Unavailable"
				r.Error = err.Error()
				issues = true
			} else {
				r.State = s.State
				r.Connected = s.Connected
				r.IP = s.IP
				r.PeerCount = len(s.Peers)
				if s.Interface != "" {
					r.Interface = s.Interface
				}
				if op == "doctor" && r.Connected {
					networksDNS = append(networksDNS, networkDNS(r.Name, r.Interface, s))
				}
				if op == "peers" {
					r.Peers = s.Peers
				}
				if r.Connected && (op == "routes" || op == "conflicts" || op == "doctor") {
					networks, err := t.client.Networks(ctx)
					if err != nil {
						return fmt.Errorf("%s: %w", t.name, err)
					}
					if op == "routes" {
						r.Networks = networks
					}
					sources = append(sources, routing.Source{Name: t.name, Interface: r.Interface, Networks: networks})
				}
			}
		}
		rows = append(rows, r)
	}
	if len(rows) == 0 && f.NArg() == 1 {
		return errors.New("instance not found")
	}
	findings := []routing.Finding{}
	if op == "doctor" || op == "conflicts" {
		if len(sources) > 0 {
			var err error
			findings, err = routes(ctx, sources)
			if err != nil {
				return err
			}
		} else if op == "conflicts" {
			return errors.New("no connected networks to check")
		}
	}
	var dns []dnsFinding
	if len(networksDNS) > 0 {
		dns = dnsFindings(networksDNS, hostResolver(ctx))
	}
	if *js {
		switch op {
		case "conflicts":
			if issues {
				return errors.New("one or more instances unavailable; run status --json")
			}
			return printJSON(findings)
		case "doctor":
			all := make([]any, 0, len(findings)+len(dns))
			for _, f := range findings {
				all = append(all, f)
			}
			for _, f := range dns {
				all = append(all, f)
			}
			return printJSON(map[string]any{"instances": rows, "findings": all})
		default:
			return printJSON(rows)
		}
	}
	w := table()
	writeRows(w, rows)
	if err := w.Flush(); err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Println("No instances registered. Run aviary help to get started.")
	}
	for _, f := range findings {
		fmt.Printf("[%s] %s\n", f.Kind, netbird.TextField(f.String()))
	}
	for _, f := range dns {
		fmt.Printf("[%s] %s\n", f.Kind, netbird.TextField(f.String()))
	}
	if issues {
		return errors.New("some instances could not be inspected")
	}
	if len(sources) > 0 && len(findings) == 0 && len(dns) == 0 && op != "routes" {
		fmt.Println("No conflicts detected in connected instances.")
	}
	return nil
}

func writeRows(w io.Writer, rows []row) {
	fmt.Fprintln(w, "INSTANCE\tDAEMON\tCONNECTED\tINTERFACE\tIP\tPEERS\tROUTING")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%t\t%s\t%s\t%d\t%s\n", r.Name, netbird.TextField(r.State), r.Connected, netbird.TextField(r.Interface), netbird.TextField(r.IP), r.PeerCount, r.Mode)
		if r.Error != "" {
			fmt.Fprintln(w, "  ", netbird.TextField(r.Error))
		}
		for _, p := range r.Peers {
			fmt.Fprintln(w, "  ", p.String())
		}
		if r.Networks != "" {
			fmt.Fprintln(w, netbird.TextBlock(r.Networks))
		}
	}
}
