package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aviary/internal/netbird"
)

func TestObservePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	spec := "work=" + path
	got, err := observe(spec)
	if err != nil {
		t.Fatal(err)
	}
	if got.name != "work" || got.client.StateDir != "" || got.client.Address != "unix://"+path {
		t.Fatalf("unexpected observed target %v", got)
	}
	for _, mode := range []os.FileMode{0777, 0770, 0702} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := observe(spec); err == nil {
			t.Fatalf("accepted directory with mode %o", mode)
		}
	}
}

func TestObserveRejectBadSocket(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"work=/", "work=relative", "../work=" + path, "work=" + alias, "work=" + dir, "work=" + dir + "/./api.sock", "work=" + dir + "/abc\x1b[H"} {
		if _, err := observe(arg); err == nil {
			t.Fatalf("accepted %q", arg)
		}
	}
}

func TestHumanTextEscapesRemoteDataAndPreservesJSON(t *testing.T) {
	rows := []row{{
		Name: "home", State: "Connected\rspoof", IP: "10.1.2.3\nrow", Interface: "wt\b0", Error: "error\x1b[2J",
		Peers:    []netbird.Peer{{FQDN: "peer\x1b[31m.test", IP: "10.1.2.4", Status: "Peer\tcolumn"}},
		Networks: "Available Networks:\n\n  - ID: Name\x1b[0m\n    Network: 10.0.0.0/8\n",
	}}
	before, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	writeRows(&b, rows)
	got := b.String()
	if strings.ContainsAny(got, "\r\x1b\b") {
		t.Fatalf("terminal controls emitted: %q", got)
	}
	for _, want := range []string{"Connected\\rspoof", "10.1.2.3\\nrow", "wt\\b0", "error\\x1b[2J", "peer\\x1b[31m.test\t10.1.2.4\tPeer\\tcolumn", "Available Networks:\n\n  - ID: Name\\x1b[0m\n    Network:"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	after, err := json.Marshal(rows)
	if err != nil || !bytes.Equal(before, after) || !bytes.Contains(after, []byte(`\u001b[31m`)) {
		t.Fatalf("changed JSON: %s %v", after, err)
	}
}
