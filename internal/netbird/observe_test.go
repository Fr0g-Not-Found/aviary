package netbird

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSocketOwnerPolicy(t *testing.T) {
	const me = 1000
	for _, tc := range []struct {
		name      string
		sock, dir uint32
		mode      os.FileMode
		ok        bool
	}{
		{"personal", me, me, os.ModeDir | 0700, true},
		{"system", 0, 0, os.ModeDir | 0755, true},
		{"foreign listener", 2000, me, os.ModeDir | 0700, false},
		{"foreign directory", me, 2000, os.ModeDir | 0700, false},
		{"shared group", me, me, os.ModeDir | 0770, false},
		{"shared world", 0, 0, os.ModeDir | 0777, false},
		{"sticky shared directory", me, 0, os.ModeDir | os.ModeSticky | 0777, false},
		{"replaced with symlink", me, me, os.ModeSymlink | 0700, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkSocketOwners(me, tc.sock, tc.dir, tc.mode); (err == nil) != tc.ok {
				t.Fatalf("unexpected policy result %v", err)
			}
		})
	}
}

func TestObserveReadOnlyWithoutState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "netbird.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	c, err := Observe(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.StateDir != "" {
		t.Fatal("external socket directory became NetBird state")
	}
	t.Setenv("NB_STATE_DIR", "/untrusted")
	t.Setenv("WT_STATE_DIR", "/untrusted")
	t.Setenv("NB_DAEMON_ADDR", "unix:/other.sock")
	ctx := context.Background()
	for _, args := range [][]string{{"status", "--json"}, {"networks", "list"}} {
		cmd, err := c.command(ctx, args...)
		if err != nil {
			t.Fatal(err)
		}
		if cmd.Args[2] != "unix:"+path {
			t.Fatalf("wrong daemon %q", cmd.Args)
		}
		for _, v := range cmd.Env {
			if strings.HasPrefix(v, "NB_") || strings.HasPrefix(v, "WT_") {
				t.Fatalf("leaked environment variable %q", strings.SplitN(v, "=", 2)[0])
			}
		}
	}
	for _, args := range [][]string{{"up"}, {"down"}, {"networks", "select"}, {"status", "--json", "--daemon-addr", "unix:/wrong"}} {
		if _, err := c.command(ctx, args...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	// A direct child of a shared directory must not become trusted just
	// because that directory was private when the CLI parsed the option.
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := c.command(ctx, "status", "--json"); err == nil {
		t.Fatal("failed to recheck socket directory")
	}
}

func TestHumanDisplay(t *testing.T) {
	p := Peer{FQDN: "peer\x1b[2J\nFAKE", IP: "1.2.3.4\tcolumn", Status: "\rOK\u202e"}
	if got, want := p.String(), "peer\\x1b[2J\\nFAKE\t1.2.3.4\\tcolumn\t\\rOK\\u202e"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, want := TextBlock("Réunion\t☀\n  \x1b]52;abc\a\b\r\u009b"), "Réunion\t☀\n  \\x1b]52;abc\\a\\b\\r\\u009b"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestObserveProtectedStickyAncestors(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	private := filepath.Join(shared, "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(private, "daemon.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := Observe(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, perm := range []os.FileMode{0777, 0775, 0702} {
		if err := os.Chmod(shared, perm); err != nil {
			t.Fatal(err)
		}
		if _, err := Observe(path); err == nil {
			t.Errorf("accepted ancestor with mode %o", perm)
		}
		if _, err := c.command(context.Background(), "status", "--json"); err == nil {
			t.Errorf("did not recheck ancestor with mode %o", perm)
		}
	}
}

func TestObserveRejectsReplacedAncestor(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a")
	private := filepath.Join(dir, "b")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(private, "c.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := Observe(path)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Observe(path); err == nil {
		t.Fatal("accepted indirect socket through symlink")
	}
	if _, err := c.command(context.Background(), "networks", "list"); err == nil {
		t.Fatal("accepted replaced ancestor")
	}
}

func TestCanonicalRuntimeAlias(t *testing.T) {
	if run, err := filepath.EvalSymlinks("/var/run"); err != nil || run != "/run" {
		t.Skip("system does not use /var/run -> /run")
	}
	if got := canonicalSocketPath("/var/run/netbird/main.sock"); got != "/run/netbird/main.sock" {
		t.Fatalf("standard run alias resolved to %q", got)
	}
	const other = "/var/runtime/s.sock"
	if got := canonicalSocketPath(other); got != other {
		t.Fatalf("changed unrelated path %q", got)
	}
}
