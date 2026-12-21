package main

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"aviary/internal/instance"
)

func accountSandbox(t *testing.T) string {
	t.Helper()
	base := sandbox(t)
	oldDir, oldOwner, oldCaller := systemUnitDir, templateOwner, lookupCaller
	t.Cleanup(func() { systemUnitDir, templateOwner, lookupCaller = oldDir, oldOwner, oldCaller })
	systemUnitDir = base
	templateOwner = uint32(os.Getuid())
	lookupCaller = func() (*user.User, error) { return &user.User{Username: "alice", Uid: "1234", HomeDir: base}, nil }
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, ".local", "state"))
	t.Setenv("HOME", base)
	return base
}
func TestSystemService(t *testing.T) {
	base := accountSandbox(t)
	ctx := context.Background()
	call := func(args ...string) {
		t.Helper()
		if err := run(ctx, args); err != nil {
			t.Fatal(err)
		}
	}
	call("add", "--system", "--dry-run", "lab")
	if _, err := os.Stat(os.Getenv("XDG_STATE_HOME")); !os.IsNotExist(err) {
		t.Fatal("dry run changed state")
	}
	call("add", "--system", "lab")
	if _, err := os.Stat(os.Getenv("XDG_CONFIG_HOME")); !os.IsNotExist(err) {
		t.Fatal("unexpected user service")
	}
	path := filepath.Join(base, templateName("alice"))
	if err := os.WriteFile(path, []byte(accountTemplate("alice", "1234")), 0644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$@" >> "$HOME/operations"
case "$2" in
 show)
  echo "FragmentPath=$HOME/aviary-alice@.service"
  echo "DropInPaths=$DROPS"
  echo "User=${OWNER:-alice}"
  echo "UnitFileState=${STATE:-disabled}"
  ;;
esac
`
	if err := os.WriteFile(systemctlBinary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	call("enable", "lab")
	call("stop", "lab")
	for _, key := range []string{"DROPS", "OWNER", "STATE"} {
		t.Setenv(key, "unexpected")
		if err := run(ctx, []string{"remove", "lab"}); err == nil {
			t.Fatal(key)
		}
		t.Setenv(key, "")
	}
	call("remove", "lab")
	out, err := os.ReadFile(filepath.Join(base, "operations"))
	if err != nil || !strings.Contains(string(out), "--system enable aviary-alice@lab.service") || strings.Contains(string(out), "--user") || strings.Contains(string(out), "daemon-reload") {
		t.Fatalf("%s: %v", out, err)
	}
	if verifyTemplate("alice", "4321") == nil {
		t.Fatal("accepted a recycled account")
	}
	if err := verifyTemplate("alice", "1234"); err != nil {
		t.Fatal(err)
	}
}
func TestAccountBoundary(t *testing.T) {
	base := accountSandbox(t)
	for _, invalid := range []string{"root", "../alice", "alice@evil", "a\nUser=root", "123", "%i", ""} {
		if instance.ValidAccount(invalid) {
			t.Fatal(invalid)
		}
	}
	template := accountTemplate("alice", "1234")
	for _, want := range []string{"User=alice\n", "NoNewPrivileges=yes", "ExecStart=/usr/bin/aviary service run %i", "CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW CAP_NET_BIND_SERVICE", "AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW CAP_NET_BIND_SERVICE"} {
		if !strings.Contains(template, want) {
			t.Fatal(want)
		}
	}
	path := filepath.Join(base, templateName("alice"))
	if err := os.WriteFile(path, []byte(template+"User=root\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if verifyTemplate("alice", "1234") == nil {
		t.Fatal("edited template accepted")
	}
	if err := run(context.Background(), []string{"add", "--system", "lab"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AVIARY_MANAGED_ACCOUNT", "bob")
	if err := run(context.Background(), []string{"service", "run", "lab"}); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatal(err)
	}
}
func TestLease(t *testing.T) {
	f, err := instance.Lease("test-" + filepath.Base(t.TempDir()) + "-test")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if other, err := instance.Lease(f.Name()); err == nil {
		other.Close()
		t.Fatal("double lease")
	}
}
