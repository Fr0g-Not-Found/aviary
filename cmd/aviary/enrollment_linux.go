package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"aviary/internal/instance"
)

const launcherGroup = "aviary"

// The privileged enrollment entry point accepts no username, group or file
// arguments. pkexec provides the real caller's UID after authentication.
func enrollCaller(ctx context.Context) error {
	uid := os.Getenv("PKEXEC_UID")
	if os.Getuid() != 0 || os.Geteuid() != 0 || !regularUID(uid) {
		return errors.New("enrollment requires administrator approval for a regular account")
	}
	u, err := user.LookupId(uid)
	if err != nil || u.Uid != uid || !instance.ValidAccount(u.Username) {
		return errors.New("unable to verify enrollment account")
	}
	if err := verifyLauncher(); err != nil {
		return err
	}
	// Only enroll an exact local account. Reject directory-service aliases.
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(string(data), "\n") {
		parts := strings.Split(entry, ":")
		if len(parts) != 7 || parts[0] != u.Username || parts[2] != uid {
			continue
		}
		cmd := exec.CommandContext(ctx, "/usr/sbin/usermod", "-aG", launcherGroup, u.Username)
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
		cmd.Dir = "/"
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	return errors.New("launcher enrollment requires a local account")
}

func verifyLauncher() error {
	var info syscall.Stat_t
	if err := syscall.Lstat(launcher, &info); err != nil {
		return err
	}
	group, err := user.LookupGroup(launcherGroup)
	if err != nil {
		return errors.New("missing aviary group. Check the installed package")
	}
	if info.Mode != syscall.S_IFREG|0750 || info.Uid != 0 || info.Gid == 0 || strconv.Itoa(int(info.Gid)) != group.Gid {
		return errors.New("expected root:aviary launcher with mode 0750")
	}
	return nil
}

func enrolled(u *user.User) (bool, error) {
	g, err := user.LookupGroup(launcherGroup)
	if err != nil {
		return false, err
	}
	ids, err := u.GroupIds()
	return slices.Contains(ids, g.Gid), err
}

func newgrpHelp(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/newgrp", "--help")
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	return cmd.Output()
}

func launcherCommand(ctx context.Context, name string) (*exec.Cmd, error) {
	if !instance.ValidName(name) {
		return nil, errors.New("invalid instance name")
	}
	if err := verifyLauncher(); err != nil {
		return nil, err
	}
	if syscall.Access(launcher, 1) == nil {
		return exec.Command(launcher, name), nil
	}
	u, err := currentAccount()
	if err != nil {
		return nil, err
	}
	ok, err := enrolled(u)
	if err != nil {
		return nil, err
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "Joining the aviary group lets %s manage VPN routes, firewall rules and DNS on this computer.\n", u.Username)
		cmd := exec.CommandContext(ctx, pkexecBinary, "--disable-internal-agent", "/usr/bin/aviary", "service", "enroll")
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("aviary group enrollment failed. An administrator can add %s to the aviary group: %w", u.Username, err)
		}
		if ok, err := enrolled(u); err != nil || !ok {
			return nil, errors.New("aviary membership not yet available. Log out and back in")
		}
	}
	// The current desktop still has its original supplementary groups. Refresh
	// only the launch process. The name above allows just [a-z][a-z0-9-]*.
	command := "exec " + launcher + " " + name
	if syscall.Access("/usr/bin/sg", 1) == nil {
		return exec.Command("/usr/bin/sg", launcherGroup, "-c", command), nil
	}
	if help, err := newgrpHelp(ctx); err == nil && strings.Contains(string(help), "--command") {
		return exec.Command("/usr/bin/newgrp", launcherGroup, "-c", command), nil
	}
	return nil, errors.New("aviary group membership approved. Log out and back in, then try again")
}
