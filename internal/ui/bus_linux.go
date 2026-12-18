package ui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// NetBird's Wails single-instance callback raises the tray window. Calling
// that endpoint directly avoids both a second launch and a Unix signal that
// WebKitGTK may have claimed for garbage collection.
const (
	uiBusName = "io.netbird.ui.SingleInstance"
	uiBusPath = "/io/netbird/ui/SingleInstance"
	busDriver = "org.freedesktop.DBus"
	busPath   = "/org/freedesktop/DBus"
)

type busCall func(ctx context.Context, dest, path, method, arg string) (string, error)

var uniqueName = regexp.MustCompile(`^:[0-9]+\.[0-9]+$`)

var sessionBus busCall = func(ctx context.Context, dest, path, method, arg string) (string, error) {
	// gdbus may introspect and activate a destination. Only contact the bus
	// itself or an existing unique connection, never an activatable UI name.
	if dest != busDriver && !uniqueName.MatchString(dest) {
		return "", errors.New("refusing a replaceable D-Bus destination")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/gdbus", "call", "--session", "--timeout", "2",
		"--dest", dest, "--object-path", path, "--method", method, arg).Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("cannot call %s on the desktop session bus (requires gdbus and a working user D-Bus session): %w", method, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (call busCall) requireVacant(ctx context.Context) error {
	reply, err := call(ctx, busDriver, busPath, busDriver+".NameHasOwner", uiBusName)
	if err != nil {
		return err
	}
	if reply != "(false,)" {
		return errors.New("cannot confirm the NetBird UI bus name is free, check for an existing window before retrying")
	}
	return nil
}

func (call busCall) owner(ctx context.Context, pid int) (string, error) {
	reply, err := call(ctx, busDriver, busPath, busDriver+".GetNameOwner", uiBusName)
	if err != nil {
		return "", fmt.Errorf("NetBird UI single-instance endpoint unavailable: %w", err)
	}
	// gdbus prints a GVariant tuple containing a single string.
	owner, start := strings.CutPrefix(reply, "('")
	owner, end := strings.CutSuffix(owner, "',)")
	if !start || !end || !uniqueName.MatchString(owner) {
		return "", errors.New("invalid NetBird UI D-Bus owner")
	}
	reply, err = call(ctx, busDriver, busPath, busDriver+".GetConnectionUnixProcessID", owner)
	if err != nil {
		return "", err
	}
	if pid <= 1 || reply != "(uint32 "+strconv.Itoa(pid)+",)" {
		return "", errors.New("NetBird UI bus owner differs from the selected desktop process, check your desktop session")
	}
	return owner, nil
}

func (call busCall) present(ctx context.Context, pid int, verify func() error) error {
	owner, err := call.owner(ctx, pid)
	if err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	// Quote the empty JSON object as a GVariant string even if the service
	// does not export introspection data. NetBird ignores launch arguments.
	reply, err := call(ctx, owner, uiBusPath, uiBusName+".SendMessage", "'{}'")
	if err != nil {
		return fmt.Errorf("NetBird UI cannot be raised through its single-instance endpoint, use its tray icon: %w", err)
	}
	if reply != "()" {
		return errors.New("unexpected reply from the NetBird UI, check its tray icon")
	}
	return nil
}
