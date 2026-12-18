package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLaunchEnv(t *testing.T) {
	desktop := []string{"HOME=/home/test", "XDG_CONFIG_HOME=/custom", "WAYLAND_DISPLAY=wayland-0", "BROWSER=brave", "OTHER=NB_PROFILE=irrelevant"}
	inherited := append(slices.Clone(desktop),
		"NB_DAEMON_ADDR=unix:///other.sock", "NB_PROFILE=other", "WT_PROFILE=other",
		"WT_SETUP_KEY=secret", "NB_SETUP_KEY=secret", "NB_STATE_DIR=/other",
		"AVIARY_UI_TARGET=stale", "NBFLEET_UI_TARGET=legacy")
	original := slices.Clone(inherited)
	got := launchEnv(inherited, Target{Name: "work", StateDir: "/work"})
	want := append(desktop, "NB_STATE_DIR=/work", "AVIARY_UI_TARGET=work")
	if !slices.Equal(got, want) || !slices.Equal(inherited, original) {
		t.Fatal("launch must filter NetBird overrides, keep desktop settings and leave the parent untouched")
	}
}

func TestSocketPath(t *testing.T) {
	for _, addr := range []string{"unix://notabsolute", "unix:///run/../etc/target", "tcp://127.0.0.1:80", "unix:////tmp/a.sock", ""} {
		if _, err := socketPath(addr); err == nil {
			t.Errorf("accepted unsafe address %q", addr)
		}
	}
	if got, err := socketPath("unix:///run/user/1000/one.sock"); err != nil || got != "/run/user/1000/one.sock" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestPrivateSwitchLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := acquire(dir); err == nil {
		second.Close()
		t.Fatal("allowed a concurrent switch")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	another, err := acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	another.Close()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := acquire(dir); err == nil {
		t.Fatal("allowed a nonprivate runtime directory")
	}
}

func TestQuitPreference(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "netbird")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := safeQuit(base); err == nil {
		t.Fatal("missing preferences permitted switching")
	}
	for _, tc := range []struct {
		json   string
		permit bool
	}{
		{"{", false},
		{"{}", false},
		{`{"keepConnectedOnQuit":"true"}`, false},
		{`{"keepConnectedOnQuit":false}`, false},
		{`{"keepConnectedOnQuit":true,"viewMode":"advanced"}`, true},
	} {
		write(t, dir, "ui-preferences.json", tc.json)
		if (safeQuit(base) == nil) != tc.permit {
			t.Errorf("preference %s", tc.json)
		}
	}
}

func TestCleanupOnlyQuitsSafeNewWindow(t *testing.T) {
	cfg := t.TempDir()
	dir := filepath.Join(cfg, "netbird")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                             string
		initial, current, exited, reject bool
		wantCall, wantError              bool
	}{
		{"safe", true, true, false, false, true, false},
		{"already exited", true, true, true, false, false, false},
		{"unsafe at launch", false, true, false, false, false, true},
		{"changed preference", true, false, false, false, false, true},
		{"unverified process", true, true, false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			val := "false"
			if tc.current {
				val = "true"
			}
			write(t, dir, "ui-preferences.json", `{"keepConnectedOnQuit":`+val+"}")
			done := make(chan struct{})
			if tc.exited {
				close(done)
			}
			called := false
			err := cleanupLaunch(cfg, tc.initial, done, func() error {
				called = true
				if tc.reject {
					return errors.New("unknown identity")
				}
				close(done)
				return nil
			})
			if called != tc.wantCall || (err != nil) != tc.wantError {
				t.Fatalf("unexpected cleanup (called=%t, err=%v)", called, err)
			}
		})
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWindowOwnership(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(binary, filepath.Join(dir, "exe")); err != nil {
		t.Fatal(err)
	}
	work := Target{"work", "unix:///run/work.sock", "/state/work"}
	home := Target{"home", "unix:///run/home.sock", "/state/home"}
	cmd := binary + "\x00--daemon-addr\x00" + work.Address + "\x00"
	env := "HOME=/home/test\x00NB_STATE_DIR=/state/work\x00AVIARY_UI_TARGET=work\x00"
	for _, tc := range []struct {
		label, cmd, env string
		targets         []Target
		permit          bool
	}{
		{"match", cmd, env, []Target{work, home}, true},
		{"window opened before rename", cmd, strings.ReplaceAll(env, "AVIARY_UI_TARGET", "NBFLEET_UI_TARGET"), []Target{work, home}, true},
		{"duplicate target marker", cmd, env + "NBFLEET_UI_TARGET=work\x00", []Target{work}, false},
		{"duplicate state", cmd, env + "NB_STATE_DIR=/state/work\x00", []Target{work}, false},
		{"daemon override", cmd, env + "NB_DAEMON_ADDR=unix:///other.sock\x00", []Target{work}, false},
		{"profile override", cmd, env + "WT_PROFILE=other\x00", []Target{work}, false},
		{"setup key", cmd, env + "NB_SETUP_KEY=secret\x00", []Target{work}, false},
		{"desktop default", binary + "\x00", env, []Target{work}, false},
		{"same address unmanaged", cmd, strings.ReplaceAll(env, "AVIARY_UI_TARGET", "UNRELATED"), []Target{work}, false},
		{"wrong daemon", strings.ReplaceAll(cmd, "work", "home"), env, []Target{work, home}, false},
		{"unknown name", cmd, env, []Target{home}, false},
		{"other state dir", cmd, strings.ReplaceAll(env, "/state/work", "/state/home"), []Target{work}, false},
		{"different user config", cmd, env + "XDG_CONFIG_HOME=/different\x00", []Target{work}, false},
		{"helper process", cmd + "--apply-privileged-settings\x00", env, []Target{work}, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			write(t, dir, "cmdline", tc.cmd)
			write(t, dir, "environ", tc.env)
			got, err := identify(dir, 1122, tc.targets, "/home/test/.config")
			if (err == nil) != tc.permit {
				t.Fatalf("result %v error %v", got, err)
			}
			if tc.permit && (got.target != work || got.pid != 1122) {
				t.Fatal(got)
			}
		})
	}
}

func TestReadyRequiresMatchingPeer(t *testing.T) {
	const rows = `u_str ESTAB 0 0 * 103 * 203 users:(("netbird-ui",pid=643,fd=51))
u_str ESTAB 0 0 /home/home.sock 203 * 103 users:(("netbird",pid=4,fd=20))
u_str ESTAB 0 0 /home/work.sock 209 * 105 users:(("netbird",pid=2,fd=17))
u_str ESTAB 0 0 * 105 * 209 users:(("netbird-ui",pid=6430,fd=24))
`
	if !linked(rows, "/home/home.sock", 643) || linked(rows, "/home/work.sock", 643) || linked(rows, "/home/home.sock", 6430) || linked(rows, "/home/home.sock.bak", 643) || linked("u_str ESTAB", "x", 42) {
		t.Fatal("did not match both ends exactly")
	}
}

func TestWaitRespectsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := wait(ctx, time.Second, func() (bool, error) { t.Fatal("unexpected call"); return false, nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestHeadlessFailsBeforeLaunch(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if err := Open(context.Background(), Target{}, nil); err == nil || !strings.Contains(err.Error(), "graphical") {
		t.Fatal(err)
	}
}
