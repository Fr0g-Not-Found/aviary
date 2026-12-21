package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"aviary/internal/instance"
)

const launcher = "/usr/lib/aviary/aviary-launch"

func checkLauncher(store instance.Store) error {
	u, err := currentAccount()
	if err != nil {
		return err
	}
	if filepath.Dir(store.Root) != filepath.Join(u.HomeDir, ".local/state") {
		return errors.New("launcher requires the account's default state directory")
	}
	if err := syscall.Access(launcher, 1); err != nil {
		return fmt.Errorf("check the installed Aviary launcher and your aviary group membership (log in again after joining): %w", err)
	}
	return nil
}

// File descriptor 3 reports startup errors and closes when the launcher
// becomes NetBird. The daemon has its own session and no terminal handles.
func startLauncher(ctx context.Context, name string) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(launcher, name)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}
	defer cmd.Process.Release()
	deadline := time.Now().Add(25 * time.Second)
	if err := r.SetReadDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { r.Close() })
	defer stop()
	data, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil {
		return fmt.Errorf("launcher handshake: %w", err)
	}
	if len(data) > 0 {
		return errors.New(strings.TrimSpace(string(data)))
	}
	return nil
}

// Identify the daemon from the private socket, never from a saved PID.
// Pin the process before checking its command and sending a signal.
func stopLauncher(ctx context.Context, store instance.Store, c instance.Config) error {
	socket := filepath.Join(store.State(c), "daemon.sock")
	conn, err := net.DialTimeout("unix", socket, 2*time.Second)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		lock, e := store.LockInstance(c)
		if e != nil {
			return e
		}
		return lock.Close()
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return err
	}
	var peer *syscall.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		peer, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if peer.Uid != uint32(os.Getuid()) || peer.Pid <= 1 {
		return errors.New("unexpected daemon owner")
	}
	proc, err := os.FindProcess(int(peer.Pid))
	if err != nil {
		return err
	}
	defer proc.Release()
	cmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", peer.Pid))
	if err != nil {
		return err
	}
	if !bytes.Equal(cmd, []byte(strings.Join(store.DaemonArgs(c), "\x00")+"\x00")) {
		return errors.New("refusing to stop an unexpected process")
	}
	conn.Close()
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		if lock, e := store.LockInstance(c); e == nil {
			return lock.Close()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s to stop: %w", c.Name, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Conversion is explicit. Never disable, stop or take over a boot service.
func useLauncher(ctx context.Context, store instance.Store, c instance.Config) error {
	if err := checkLauncher(store); err != nil {
		return err
	}
	if c.Launcher {
		return nil
	}
	u, err := currentAccount()
	if err != nil {
		return err
	}
	if c.Account != u.Username {
		return errors.New("expected your own managed system instance")
	}
	out, err := exec.CommandContext(ctx, systemctlBinary, "--system", "show", "--property=ActiveState,UnitFileState,LoadState", c.Unit()).Output()
	if err != nil {
		return fmt.Errorf("inspect existing unit: %w", err)
	}
	props := map[string]string{}
	for _, s := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(s, "=")
		props[k] = v
	}
	disabled := props["UnitFileState"] == "disabled" && props["LoadState"] == "loaded"
	absent := props["LoadState"] == "not-found" && props["UnitFileState"] == ""
	if props["ActiveState"] != "inactive" || !(disabled || absent) {
		return fmt.Errorf("disable boot startup and stop %s before switching", c.Unit())
	}
	return store.UseLauncher(c)
}
