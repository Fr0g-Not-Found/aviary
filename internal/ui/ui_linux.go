// Package ui opens the official, single-instance NetBird desktop application.
package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Target struct {
	Name, Address, StateDir string
}

const binary = "/usr/bin/netbird-ui"

func netbirdVar(key string) bool {
	return strings.HasPrefix(key, "NB_") || strings.HasPrefix(key, "WT_")
}

func launchEnv(parent []string, target Target) []string {
	// Keep XDG and browser settings intact for SSO, without passing along
	// credentials or configuration from another daemon or UI launch.
	env := make([]string, 0, len(parent)+2)
	for _, v := range parent {
		key, _, _ := strings.Cut(v, "=")
		if netbirdVar(key) || key == "AVIARY_UI_TARGET" || key == "NBFLEET_UI_TARGET" {
			continue
		}
		env = append(env, v)
	}
	return append(env, "NB_STATE_DIR="+target.StateDir, "AVIARY_UI_TARGET="+target.Name)
}

func socketPath(addr string) (string, error) {
	path, ok := strings.CutPrefix(addr, "unix://")
	if !ok || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("expected an absolute Unix daemon socket")
	}
	return path, nil
}

// Open only takes over a window previously launched by Aviary. Switching
// restarts the desktop application, never either NetBird daemon.
func Open(ctx context.Context, target Target, known []Target) error {
	if os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("DISPLAY") == "" {
		return errors.New("open the UI from a graphical desktop session")
	}
	// pidfd_open and pidfd_send_signal use asm-generic numbers on these platforms.
	switch runtime.GOARCH {
	case "amd64", "arm64", "386", "arm", "riscv64", "loong64":
	default:
		return errors.New("UI switching requires pidfd support on this architecture")
	}
	if st, err := os.Stat(binary); err != nil || !st.Mode().IsRegular() || st.Mode()&0111 == 0 {
		return fmt.Errorf("NetBird desktop executable unavailable at %s", binary)
	}
	socket, err := socketPath(target.Address)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(socket); err != nil || st.Mode()&os.ModeSocket == 0 || !owned(st) {
		return fmt.Errorf("start %s first (expected a user-owned daemon socket)", target.Name)
	}
	lock, err := acquire(os.Getenv("XDG_RUNTIME_DIR"))
	if err != nil {
		return err
	}
	defer lock.Close()

	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("contact %s before switching: %w", target.Name, err)
	}
	conn.Close()

	cfg, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	known = append([]Target{target}, known...)
	old, err := current(known, cfg)
	if err != nil {
		return err
	}
	if old != nil {
		const pidfdOpen = 434
		fd, _, errno := syscall.Syscall(pidfdOpen, uintptr(old.pid), 0, 0)
		if errno != 0 {
			return fmt.Errorf("pin NetBird UI process: %w", errno)
		}
		defer syscall.Close(int(fd))
		if old.target == target {
			return old.show(ctx, cfg, socket, int(fd))
		}
		if _, err := sessionBus.owner(ctx, old.pid); err != nil {
			return err
		}
		if err := safeQuit(cfg); err != nil {
			return err
		}
		if err := old.quit(ctx, cfg, int(fd)); err != nil {
			return err
		}
		if err := wait(ctx, 6*time.Second, func() (bool, error) {
			w, err := current(known, cfg)
			return w == nil, err
		}); err != nil {
			return fmt.Errorf("wait for the previous window to close: %w", err)
		}
	}
	// Refuse a second launch when another desktop owns the single-instance
	// name, even if its process could not be seen under /proc.
	if err := sessionBus.requireVacant(ctx); err != nil {
		return err
	}
	// Pin this child at creation. Cleanup must never target a pre-existing
	// window or a process that reused the child's PID after a failed launch.
	fd := -1
	canQuit := safeQuit(cfg) == nil
	cmd := exec.Command(binary, "--daemon-addr", target.Address)
	cmd.Env = launchEnv(os.Environ(), target)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, PidFD: &fd}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start NetBird desktop: %w", err)
	}
	if fd >= 0 {
		defer syscall.Close(fd)
	}
	child := window{cmd.Process.Pid, target}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	if err := child.show(ctx, cfg, socket, fd); err != nil {
		cleanupErr := cleanupLaunch(cfg, canQuit, done, func() error {
			return child.quit(context.Background(), cfg, fd)
		})
		if cleanupErr != nil {
			return fmt.Errorf("%w. The new window may still be open (%v). Check Stay Connected After Quitting, then close that window manually before retrying", err, cleanupErr)
		}
		return err
	}
	return nil
}

func (w window) show(ctx context.Context, cfg, socket string, fd int) error {
	if err := wait(ctx, 12*time.Second, func() (bool, error) {
		return w.ready(ctx, socket)
	}); err != nil {
		return fmt.Errorf("could not confirm NetBird UI connected to %s: %w", w.target.Name, err)
	}
	return sessionBus.present(ctx, w.pid, func() error {
		return w.verifyPinned(cfg, fd)
	})
}

func cleanupLaunch(cfg string, canQuit bool, done <-chan struct{}, terminate func() error) error {
	select {
	case <-done:
		return nil
	default:
	}
	if !canQuit {
		return errors.New("could not verify safe quit at startup")
	}
	if err := safeQuit(cfg); err != nil {
		return err
	}
	if err := terminate(); err != nil {
		return err
	}
	select {
	case <-done:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("timed out waiting for the window to close")
	}
}

func wait(ctx context.Context, limit time.Duration, check func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ok, err := check(); err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func owned(st os.FileInfo) bool {
	stat, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

func acquire(dir string) (*os.File, error) {
	st, err := os.Lstat(dir)
	if err != nil || !filepath.IsAbs(dir) || !st.IsDir() || !owned(st) || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("a private XDG_RUNTIME_DIR is required")
	}
	f, err := os.OpenFile(filepath.Join(dir, "aviary-ui.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock NetBird UI (another switch may be in progress): %w", err)
	}
	return f, nil
}

func safeQuit(configDir string) error {
	var prefs struct {
		Keep bool `json:"keepConnectedOnQuit"`
	}
	b, err := os.ReadFile(filepath.Join(configDir, "netbird", "ui-preferences.json"))
	if err != nil || json.Unmarshal(b, &prefs) != nil || !prefs.Keep {
		return errors.New("enable Stay Connected After Quitting in NetBird before switching windows")
	}
	return nil
}

type window struct {
	pid    int
	target Target
}

func current(known []Target, cfg string) (*window, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var found *window
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		dir := "/proc/" + e.Name()
		exe, err := os.Readlink(dir + "/exe")
		if err != nil || strings.TrimSuffix(exe, " (deleted)") != binary {
			continue
		}
		st, err := os.Stat(dir)
		if err != nil || !owned(st) {
			continue
		}
		w, err := identify(dir, pid, known, cfg)
		if err != nil {
			return nil, err
		}
		if found != nil {
			return nil, errors.New("multiple NetBird windows found, close extras first")
		}
		found = w
	}
	return found, nil
}

// Require our exact launch arguments and configuration before signalling.
// An unknown window may operate a VPN managed by another application.
func identify(dir string, pid int, known []Target, cfg string) (*window, error) {
	unmanaged := errors.New("another NetBird UI is running, quit it manually before switching")
	exe, err := os.Readlink(dir + "/exe")
	if err != nil || exe != binary {
		return nil, unmanaged
	}
	cmd, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return nil, unmanaged
	}
	env, err := os.ReadFile(dir + "/environ")
	if err != nil {
		return nil, unmanaged
	}
	var state, name, desktop, home string
	for _, v := range strings.Split(string(env), "\x00") {
		key, val, _ := strings.Cut(v, "=")
		switch key {
		case "NB_STATE_DIR":
			if state != "" || val == "" {
				return nil, unmanaged
			}
			state = val
		case "AVIARY_UI_TARGET", "NBFLEET_UI_TARGET":
			if name != "" || val == "" {
				return nil, unmanaged
			}
			name = val
		case "XDG_CONFIG_HOME":
			desktop = val
		case "HOME":
			home = val
		default:
			if netbirdVar(key) {
				return nil, unmanaged
			}
		}
	}
	if desktop == "" && home != "" {
		desktop = filepath.Join(home, ".config")
	}
	if desktop != cfg || name == "" || state == "" {
		return nil, unmanaged
	}
	for _, t := range known {
		if name == t.Name && state == t.StateDir && string(cmd) == binary+"\x00--daemon-addr\x00"+t.Address+"\x00" {
			return &window{pid, t}, nil
		}
	}
	return nil, unmanaged
}

// Reconfirm ownership while the process is pinned. A recycled PID cannot
// match a pidfd belonging to an exited process.
func (w window) verifyPinned(cfg string, fd int) error {
	if fd < 0 {
		return errors.New("no pidfd available for this launch")
	}
	if _, err := identify("/proc/"+strconv.Itoa(w.pid), w.pid, []Target{w.target}, cfg); err != nil {
		return err
	}
	info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(info), "\n") {
		if value, ok := strings.CutPrefix(line, "Pid:"); ok && strings.TrimSpace(value) == strconv.Itoa(w.pid) {
			return nil
		}
	}
	return errors.New("NetBird UI process changed before verification")
}

func (w window) quit(ctx context.Context, cfg string, fd int) error {
	if err := w.verifyPinned(cfg, fd); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	const pidfdSendSignal = 424
	_, _, errno := syscall.Syscall6(pidfdSendSignal, uintptr(fd), uintptr(syscall.SIGTERM), 0, 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("signal NetBird UI: %w", errno)
	}
	return nil
}

func (w window) ready(ctx context.Context, socket string) (bool, error) {
	if _, err := os.Stat("/proc/" + strconv.Itoa(w.pid) + "/exe"); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := exec.CommandContext(ctx, "/usr/bin/ss", "-Hxnp").Output()
	if err != nil {
		return false, fmt.Errorf("inspect Unix connections with ss: %w", err)
	}
	return linked(string(rows), socket, w.pid), nil
}

// Match both ends of a connected Unix stream. A socket file by itself does
// not prove the desktop has attached to the requested daemon.
func linked(rows, socket string, pid int) bool {
	client := map[string]bool{}
	server := map[string]bool{}
	marker := fmt.Sprintf("\"netbird-ui\",pid=%d,", pid)
	for _, row := range strings.Split(rows, "\n") {
		f := strings.Fields(row)
		if len(f) < 8 || f[0] != "u_str" || f[1] != "ESTAB" {
			continue
		}
		if strings.Contains(row, marker) {
			client[f[7]] = true
		}
		if f[4] == socket {
			server[f[5]] = true
		}
	}
	for inode := range client {
		if server[inode] {
			return true
		}
	}
	return false
}
