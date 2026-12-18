package netbird

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This stand-in accepts the CLI protocol only. Tests use a dummy Unix
// socket and do not access the desktop or change routes.
func fakeClient(t *testing.T, status string) Client {
	t.Helper()
	dir := t.TempDir()
	c := Client{
		Binary:   filepath.Join(dir, "fake netbird"),
		Address:  "unix://" + filepath.Join(dir, "work.sock"),
		StateDir: filepath.Join(dir, "state"),
	}
	sock := strings.TrimPrefix(c.Address, "unix://")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	t.Setenv("PROBE_ADDR", "unix:"+sock)
	t.Setenv("PROBE_STATE", c.StateDir)
	t.Setenv("PROBE_LOG", filepath.Join(dir, "commands"))
	t.Setenv("PROBE_STATUS", status)
	t.Setenv("NB_DAEMON_ADDR", "unix:///wrong.sock")
	t.Setenv("WT_PROFILE", "wrong")
	t.Setenv("NB_STATE_DIR", "/wrong")
	t.Setenv("NB_SETUP_KEY", "dummy")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "desktop profile"))
	t.Setenv("PROBE_CONFIG_HOME", os.Getenv("XDG_CONFIG_HOME"))
	script := `#!/bin/sh
set -eu
test "$1" = --daemon-addr && test "$2" = "$PROBE_ADDR" || exit 61
test "$NB_STATE_DIR" = "$PROBE_STATE"
test "$XDG_CONFIG_HOME" = "$PROBE_CONFIG_HOME"
if env | grep -qE '^(NB_DAEMON_ADDR|NB_SETUP_KEY|WT_PROFILE)='; then exit 62; fi
shift 2
echo "$*" >> "$PROBE_LOG"
case "$1" in
  status) test "$2" = --json; echo "$PROBE_STATUS";;
  networks) test "$2" = list; echo 'Available Networks:';;
  up|down) exit "${PROBE_RC:-0}";;
  *) exit 63;;
esac
`
	if err := os.WriteFile(c.Binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return c
}

func commands(t *testing.T) string {
	t.Helper()
	out, err := os.ReadFile(os.Getenv("PROBE_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

const connected = `{
  "daemonStatus":"Connected", "management":{"connected":true},
  "fqdn":"desktop.test", "dnsServers":[{"enabled":true,"domains":["private.test"]}],
  "netbirdIp":"100.76.2.4/16","profileName":"aviary-work", "interfaceName":"wt30",
  "peers":{"details":[{"netbirdIp":"100.76.3.4","fqdn":"peer.test","status":"Connected"}]}
}`

func TestStatus(t *testing.T) {
	c := fakeClient(t, strings.ReplaceAll(connected, "\n", ""))
	got, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.FQDN != "desktop.test" || len(got.DNS) != 1 || !got.DNS[0].Enabled || strings.Join(got.DNS[0].Domains, ",") != "private.test" {
		t.Fatal("missing DNS metadata")
	}
	if !got.Connected || got.IP != "100.76.2.4/16" || got.Interface != "wt30" ||
		got.Profile != "aviary-work" || len(got.Peers) != 1 ||
		got.Peers[0].String() != "peer.test\t100.76.3.4\tConnected" {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestUnexpectedDNSMetadataDoesNotBreakStatus(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Connected","management":{"connected":true},"fqdn":{},"dnsServers":{"groups":[]}}`)
	s, err := c.Status(context.Background())
	if err != nil || !s.Connected || s.FQDN != "" || len(s.DNS) != 0 {
		t.Fatalf("unexpected status %+v: %v", s, err)
	}
}

func TestStatusStates(t *testing.T) {
	for _, state := range []string{"NeedsLogin", "LoginFailed", "SessionExpired", "Idle", "Connecting", "Connected"} {
		t.Run(state, func(t *testing.T) {
			c := fakeClient(t, `{"daemonStatus":"`+state+`","management":{"connected":false},"netbirdIp":"-","peers":{"details":null}}`)
			got, err := c.Status(context.Background())
			if err != nil || got.State != state || got.Connected || got.Peers == nil || got.IP != "" {
				t.Fatalf("status %+v, error %v", got, err)
			}
		})
	}
}

func TestInvalidStatusAndCancellation(t *testing.T) {
	for _, status := range []string{"", "null", "error", "{}", `{"daemonStatus":12}`} {
		c := fakeClient(t, status)
		if _, err := c.Status(context.Background()); err == nil {
			t.Fatalf("accepted status %q", status)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := fakeClient(t, connected)
	if _, err := c.Status(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wanted canceled, got %v", err)
	}
}

func TestFlow(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"NeedsLogin"}`)
	ctx := context.Background()
	if err := c.Up(ctx, "aviary-work", "https://vpn.example.com", "wt30", 51900); err != nil {
		t.Fatal(err)
	}
	got, err := c.Networks(ctx)
	if err != nil || got != "Available Networks:\n" {
		t.Fatalf("networks %q, error %v", got, err)
	}
	if err := c.Down(ctx); err != nil {
		t.Fatal(err)
	}
	const want = "status --json\nup --profile aviary-work --management-url https://vpn.example.com --interface-name wt30 --wireguard-port 51900\nnetworks list\ndown\n"
	if log := commands(t); log != want {
		t.Fatalf("unexpected CLI requests: %q", log)
	}
	if os.Getenv("NB_STATE_DIR") != "/wrong" {
		t.Fatal("mutated parent process environment")
	}
}

func TestUpDoesNotSwitchLiveSession(t *testing.T) {
	c := fakeClient(t, strings.ReplaceAll(connected, "\n", ""))
	ctx := context.Background()
	err := c.Up(ctx, "aviary-work", "https://vpn.example.com", "wt30", 51900)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Up(ctx, "aviary-home", "https://home.example.com", "wt40", 51901)
	if err == nil {
		t.Fatal("accepted another active profile")
	}
	if log := commands(t); log != "status --json\nstatus --json\n" {
		t.Fatalf("restarted active session: %q", log)
	}
}

func TestNoDefaultDaemonOrProfile(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Idle"}`)
	ctx := context.Background()
	for _, profile := range []string{"", "default", "personal", "aviary-", "aviary-../unsafe", "nbfleet-", "nbfleet-../unsafe"} {
		if err := c.Up(ctx, profile, "https://vpn.example.com", "wt30", 51900); err == nil {
			t.Fatalf("accepted %q", profile)
		}
	}
	for _, addr := range []string{"", "unix://relative", "tcp://localhost:1000", "unix:///"} {
		c.Address = addr
		if err := c.Down(ctx); err == nil {
			t.Fatalf("accepted %q", addr)
		}
	}
	if _, err := os.Stat(os.Getenv("PROBE_LOG")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected CLI launch: %v", err)
	}
}

func TestCommandFailures(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Idle"}`)
	t.Setenv("PROBE_RC", "1")
	ctx := context.Background()
	if err := c.Up(ctx, "aviary-work", "https://vpn.example.com", "wt30", 51900); err == nil {
		t.Fatal("ignored failed login")
	}
	if err := c.Down(ctx); err == nil {
		t.Fatal("ignored failed disconnect")
	}
}

func TestGuardUnsafeSettings(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Idle"}`)
	ctx := context.Background()
	for _, server := range []string{"", "http://insecure.example", "https://user:password@vpn.test", "https://vpn.test?token=123", "https://vpn.test?"} {
		if err := c.Up(ctx, "aviary-work", server, "wt30", 51900); err == nil {
			t.Errorf("accepted invalid management URL %q", server)
		}
	}
	for _, port := range []int{0, -1, 65536} {
		if err := c.Up(ctx, "aviary-work", "https://vpn.test", "wt30", port); err == nil {
			t.Errorf("accepted port %d", port)
		}
	}
	for _, state := range []string{"", "./relative", "/"} {
		c.StateDir = state
		if _, err := c.Networks(ctx); err == nil {
			t.Errorf("accepted invalid state %q", state)
		}
	}
	if _, err := os.Stat(os.Getenv("PROBE_LOG")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected CLI launch: %v", err)
	}
}

func TestStatusLegacyInterfaceLookup(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Connected","management":{"connected":true},"netbirdIp":"127.0.0.1/8"}`)
	got, err := c.Status(context.Background())
	if err != nil || got.IP != "127.0.0.1/8" || !got.Connected {
		t.Fatalf("result %+v, error %v", got, err)
	}
	if got.Interface != "" && got.Interface != "lo" {
		t.Errorf("unexpected Linux loopback device %q", got.Interface)
	}
	if localInterface("invalid") != "" {
		t.Error("resolved an invalid address")
	}
}

func TestConnectingUp(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Connecting","profileName":"aviary-work"}`)
	if err := c.Up(context.Background(), "aviary-work", "https://vpn.example.com", "wt30", 51900); err == nil {
		t.Fatal("reported success before management was connected")
	}
	if log := commands(t); log != "status --json\n" {
		t.Fatalf("interrupted login: %q", log)
	}
}

func TestAbsentSocketNeverInvokesSystemClient(t *testing.T) {
	c := fakeClient(t, `{"daemonStatus":"Idle"}`)
	missing := filepath.Join(c.StateDir, "missing.sock")
	c.Address = "unix://" + missing
	ctx := context.Background()
	if _, err := c.Status(ctx); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := c.Up(ctx, "aviary-work", "https://vpn.example.com", "avi1", 52821); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := c.Down(ctx); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missing, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.Down(ctx); err == nil {
		t.Fatal("accepted regular file")
	}
	if _, err := os.Stat(os.Getenv("PROBE_LOG")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("CLI ran despite missing socket")
	}
}

func TestExistingProfile(t *testing.T) {
	c := fakeClient(t, strings.ReplaceAll(strings.ReplaceAll(connected, "\n", ""), "aviary-work", "nbfleet-work"))
	if err := c.Up(context.Background(), "nbfleet-work", "https://vpn.example.com", "nbf1", 52821); err != nil {
		t.Fatal(err)
	}
	if commands(t) != "status --json\n" {
		t.Fatal("restarted existing session")
	}
}
