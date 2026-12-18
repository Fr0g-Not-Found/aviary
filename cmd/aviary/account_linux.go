package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"aviary/internal/instance"
)

// Only an administrator can provision a template. Never read a profile,
// invoke the checkout or import user-controlled environment files as root.
var systemUnitDir = "/etc/systemd/system"
var pkexecBinary = "/usr/bin/pkexec"
var lookupCaller = user.Current
var templateOwner uint32 // UID 0 for the system manager

func templateName(account string) string { return "aviary-" + account + "@.service" }

func accountTemplate(account, uid string) string {
	return fmt.Sprintf(`[Unit]
Description=Aviary NetBird instance %%i for %s
After=network.target

[Service]
Type=exec
User=%s
UMask=0077
Environment=PATH=/usr/bin:/bin
Environment=AVIARY_MANAGED_ACCOUNT=%s
Environment=AVIARY_MANAGED_UID=%s
UnsetEnvironment=XDG_STATE_HOME XDG_CONFIG_HOME
ExecStart=/usr/bin/aviary service run %%i
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
PrivateTmp=yes
LockPersonality=yes
ProtectClock=yes
RestrictSUIDSGID=yes
ProtectSystem=full
ProtectKernelModules=yes
ProtectControlGroups=yes
Restart=on-failure
RestartPreventExitStatus=78
RestartSec=5

[Install]
WantedBy=multi-user.target
`, account, account, account, uid)
}

func currentAccount() (*user.User, error) {
	u, err := lookupCaller()
	if err != nil {
		return nil, err
	}
	if !instance.ValidAccount(u.Username) || u.Uid == "0" {
		return nil, errors.New("use a regular Linux account with a local username")
	}
	return u, nil
}

func verifyTemplate(account, uid string) error {
	if !instance.ValidAccount(account) {
		return errors.New("invalid account name")
	}
	path := filepath.Join(systemUnitDir, templateName(account))
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != templateOwner {
		return fmt.Errorf("unsafe service template %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if uid == "" {
		_, tail, ok := strings.Cut(string(data), "\nEnvironment=AVIARY_MANAGED_UID=")
		if !ok {
			return errors.New("unrecognized system service")
		}
		uid, _, _ = strings.Cut(tail, "\n")
		if _, err := strconv.ParseUint(uid, 10, 32); err != nil {
			return err
		}
	}
	if string(data) != accountTemplate(account, uid) {
		return fmt.Errorf("unexpected service template %s", path)
	}
	return nil
}

func authorize(ctx context.Context, account string) error {
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return errors.New("administrator authorization required")
	}
	if !instance.ValidAccount(account) {
		return errors.New("invalid account name")
	}
	u, err := user.Lookup(account)
	if err != nil {
		return err
	}
	if u.Username != account || !regularUID(u.Uid) {
		return errors.New("expected a regular local account above the system UID range")
	}
	if uid, ok := os.LookupEnv("PKEXEC_UID"); ok && uid != u.Uid {
		return errors.New("account does not match the caller")
	}
	path := filepath.Join(systemUnitDir, templateName(account))
	if err := verifyTemplate(account, u.Uid); errors.Is(err, os.ErrNotExist) {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			return e
		}
		_, e = f.WriteString(accountTemplate(account, u.Uid))
		if e = errors.Join(e, f.Chmod(0644), f.Close()); e != nil {
			os.Remove(path)
			return e
		}
	} else if err != nil {
		return err
	}
	return reload(ctx)
}

func reload(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, systemctlBinary, "--system", "daemon-reload")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("reload systemd: %w", err)
	}
	return nil
}

func systemService(ctx context.Context, store instance.Store, c instance.Config, op string) error {
	u, err := currentAccount()
	if err != nil {
		return err
	}
	if c.Account != u.Username || filepath.Dir(store.Root) != filepath.Join(u.HomeDir, ".local", "state") {
		return errors.New("managed services require the registering account and default state directory. Use --external for a custom location")
	}
	if err := verifyTemplate(c.Account, u.Uid); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if op == "remove" {
			return nil
		}
		if op != "up" && op != "enable" {
			return errors.New("no system service is registered for this account")
		}
		if st, err := os.Lstat("/usr/bin/aviary"); err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != 0 {
			return errors.New("managed services require an administrator-installed /usr/bin/aviary. Use --external for a separate supervisor")
		}
		fmt.Fprintf(os.Stderr, "Approving %s lets their NetBird services change routes, firewall rules and DNS for this computer.\n", c.Account)
		cmd := exec.CommandContext(ctx, pkexecBinary, "--disable-internal-agent", "/usr/bin/aviary", "service", "authorize", c.Account)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("approval failed. An administrator can run sudo /usr/bin/aviary service authorize %s: %w", c.Account, err)
		}
		if err := verifyTemplate(c.Account, u.Uid); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, systemctlBinary, "--system", "show", "--property=FragmentPath,DropInPaths,User,UnitFileState", c.Unit()).Output()
	if err != nil {
		return fmt.Errorf("inspect %s: %w", c.Unit(), err)
	}
	props := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		props[k] = v
	}
	dropIns, reported := props["DropInPaths"]
	if !reported || len(props) != 4 || props["User"] != u.Username || dropIns != "" || props["FragmentPath"] != filepath.Join(systemUnitDir, templateName(c.Account)) {
		return fmt.Errorf("refusing to manage %s with an unexpected owner or definition", c.Unit())
	}
	if op == "remove" {
		switch props["UnitFileState"] {
		case "enabled", "enabled-runtime":
			return errors.New("disable automatic startup with aviary disable " + c.Name + " before removal")
		case "disabled", "static", "indirect":
			return instanceControl(ctx, c, "stop")
		default:
			return errors.New("unexpected service state, refusing removal")
		}
	}
	return nil
}

func instanceControl(ctx context.Context, c instance.Config, op string) error {
	if c.Account == "" {
		return control(ctx, op, c.Unit())
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, systemctlBinary, "--system", op, c.Unit())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl %s %s: %w", op, c.Unit(), err)
	}
	return nil
}

// A kernel-held lease prevents two users from claiming the same slot or
// advanced table concurrently, including during startup before links exist.
func lease(name string) (*os.File, error) {
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: "@aviary-" + name}); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("Aviary %s is already reserved or unavailable: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func slotLease(slot int) (*os.File, error) { return lease("slot-" + strconv.Itoa(slot)) }

func regularUID(value string) bool {
	id, err := strconv.ParseUint(value, 10, 32)
	if err != nil || id == 0 || id == 65534 {
		return false
	}
	min := uint64(1000)
	if b, e := os.ReadFile("/etc/login.defs"); e == nil {
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == "UID_MIN" {
				if n, e := strconv.ParseUint(fields[1], 10, 32); e == nil {
					min = n
				}
				break
			}
		}
	}
	return id >= min
}

func approvals() error {
	entries, err := os.ReadDir(systemUnitDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), "aviary-")
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, "@.service")
		if ok && verifyTemplate(name, "") == nil {
			fmt.Println(name)
		}
	}
	return nil
}

func revoke(ctx context.Context, account string) error {
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return errors.New("administrator authorization required")
	}
	if err := verifyTemplate(account, ""); err != nil {
		return err
	}
	pattern := "aviary-" + account + "@*.service"
	for _, query := range [][]string{{"list-units", "--state=active,activating,deactivating,reloading"}, {"list-unit-files", "--state=enabled,enabled-runtime"}} {
		args := append([]string{"--system", "--no-pager", "--no-legend", "--plain"}, query...)
		cmd := exec.CommandContext(ctx, systemctlBinary, append(args, pattern)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("check existing services: %w", err)
		}
		if len(strings.TrimSpace(string(out))) != 0 {
			return errors.New("disable and stop this account's instances before revoking approval")
		}
	}
	if err := os.Remove(filepath.Join(systemUnitDir, templateName(account))); err != nil {
		return err
	}
	return reload(ctx)
}
