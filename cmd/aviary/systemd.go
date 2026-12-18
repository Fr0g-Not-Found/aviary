package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"aviary/internal/instance"
)

var systemctlBinary = "/usr/bin/systemctl"

func checkOverrides(ctx context.Context, store instance.Store, c instance.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, systemctlBinary, "--user", "show", "--property=FragmentPath,DropInPaths", c.Unit()).Output()
	if err != nil {
		return fmt.Errorf("checking %s: %w", c.Unit(), err)
	}
	expected := filepath.Join(store.UnitDir, c.Unit())
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	fragment := "FragmentPath=" + expected
	if len(lines) != 2 || !((lines[0] == fragment && lines[1] == "DropInPaths=") || (lines[1] == fragment && lines[0] == "DropInPaths=")) {
		return fmt.Errorf("refusing to manage %s with an unexpected unit path or override", c.Unit())
	}
	return nil
}

func control(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, systemctlBinary, append([]string{"--user"}, args...)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl --user %s: %w", args[0], err)
	}
	return nil
}
