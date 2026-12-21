package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"aviary/internal/instance"
	"aviary/internal/netbird"
	"aviary/internal/ui"
)

const help = `Aviary • multiple NetBird connections for Linux

  aviary add [--management-url URL] [--legacy-routing] [--launcher | --system | --external] [--dry-run] NAME
  aviary service use-launcher NAME  Switch a stopped, disabled system instance to the launcher
  aviary service run NAME        Run the registered daemon in the foreground
  aviary service template        Preview the system service for this account
  aviary service authorize USER  Approve a Linux account for system services (administrator)
  aviary service approvals       List accounts with approved system templates
  aviary service revoke USER     Remove approval after stopping and disabling instances
  aviary service migrate NAME    Update an older generated systemd unit
  aviary start NAME             Start a launcher daemon without requesting sign-in
  aviary up NAME                 Connect using browser SSO, starting a managed service if needed
  aviary down NAME               Disconnect, keeping credentials
  aviary enable|disable NAME     Enable or disable service startup at boot
  aviary stop NAME               Stop this service
  aviary remove NAME             Archive a disabled instance
  aviary ui [NAME]               Open a connection in the NetBird UI client
  aviary list|status|peers [NAME]
  aviary routes|conflicts [NAME]
  aviary doctor [NAME]          Check connection status, routes and private DNS

Read-only commands accept --json and repeatable --observe NAME=/absolute/socket.
Observed sockets are never registered or controlled. Omit NAME for cross-instance checks.
Use one advanced instance at most. Set --legacy-routing on additional instances.`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "aviary:", err)
		if len(os.Args) >= 3 && os.Args[1] == "service" && os.Args[2] == "run" {
			os.Exit(78)
		}
		os.Exit(1)
	}
}

type target struct {
	name, iface string
	client      netbird.Client
}

func (t target) gui() ui.Target {
	return ui.Target{Name: t.name, StateDir: t.client.StateDir, Address: t.client.Address}
}
func managed(store instance.Store, c instance.Config) target {
	return target{c.Name, c.Interface(), netbird.Client{Binary: "/usr/bin/netbird", Address: store.Address(c), StateDir: store.State(c)}}
}
func paths() (instance.Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return instance.Store{}, err
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return instance.Store{}, err
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	if !filepath.IsAbs(state) || !filepath.IsAbs(cfg) {
		return instance.Store{}, errors.New("expected absolute XDG directories")
	}
	return instance.Open(state, filepath.Join(cfg, "systemd", "user"))
}
func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(help)
		return nil
	}
	op := args[0]
	if op == "service" {
		if len(args) == 2 && args[1] == "enroll" {
			return enrollCaller(ctx)
		}
		if len(args) == 2 && args[1] == "approvals" {
			return approvals()
		}
		if len(args) == 3 {
			switch args[1] {
			case "authorize":
				return authorize(ctx, args[2])
			case "revoke":
				return revoke(ctx, args[2])
			}
		}
	}
	store, err := paths()
	if err != nil {
		return err
	}
	switch op {
	case "status", "list", "peers", "routes", "conflicts", "doctor":
		return read(ctx, store, op, args[1:])
	case "service":
		if len(args) == 2 && args[1] == "template" {
			u, err := currentAccount()
			if err != nil {
				return err
			}
			fmt.Print(accountTemplate(u.Username, u.Uid))
			return nil
		}
		if len(args) != 3 || !instance.ValidName(args[2]) {
			return errors.New("usage: aviary service run|migrate|use-launcher NAME")
		}
		switch args[1] {
		case "run":
			return foreground(ctx, store, args[2])
		case "migrate", "use-launcher":
			op = args[1]
			args = args[1:]
		default:
			return errors.New("usage: aviary service run|migrate|use-launcher NAME")
		}
	case "add", "ui", "start", "up", "down", "stop", "enable", "disable", "remove":
	default:
		return fmt.Errorf("unknown command %q. Run aviary help", op)
	}
	if op == "add" {
		return add(store, args[1:])
	}
	if (len(args) != 2 && !(op == "ui" && len(args) == 1)) || len(args) == 2 && !instance.ValidName(args[1]) {
		return fmt.Errorf("usage: aviary %s NAME", op)
	}
	lock, err := store.Lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	all, err := store.List()
	if err != nil {
		return err
	}
	if op == "ui" && len(args) == 1 {
		if len(all) == 0 {
			return errors.New("no instances registered")
		}
		for i, c := range all {
			fmt.Printf("  %d  %s\n", i+1, c.Name)
		}
		fmt.Print("Open which instance? ")
		in := bufio.NewScanner(os.Stdin)
		if !in.Scan() {
			return errors.New("selection cancelled")
		}
		choice := strings.TrimSpace(in.Text())
		if idx, e := strconv.Atoi(choice); e == nil && idx > 0 && idx <= len(all) {
			choice = all[idx-1].Name
		}
		args = append(args, choice)
	}
	for _, c := range all {
		if c.Name != args[1] {
			continue
		}
		if op == "use-launcher" {
			return useLauncher(ctx, store, c)
		}
		if op == "migrate" {
			if c.External || c.Account != "" {
				return errors.New("only old user units need migration")
			}
			if err := checkOverrides(ctx, store, c); err != nil {
				return err
			}
			if err := store.Migrate(c); err != nil {
				return err
			}
			return control(ctx, "daemon-reload")
		}
		if err := store.CheckUnit(c); err != nil {
			return err
		}
		t := managed(store, c)
		if op == "ui" {
			known := make([]ui.Target, 0, len(all))
			for _, x := range all {
				known = append(known, managed(store, x).gui())
			}
			return ui.Open(ctx, t.gui(), known)
		}
		if op == "start" && !c.Launcher {
			return errors.New("start is for launcher instances. Use aviary up to connect a managed instance")
		}
		if op == "down" {
			return t.client.Down(ctx)
		}
		if c.Account != "" {
			if err := systemService(ctx, store, c, op); err != nil {
				return err
			}
		} else if c.Launcher {
			switch op {
			case "stop":
				return stopLauncher(ctx, store, c)
			case "up", "start":
				if err := checkLauncher(store); err != nil {
					return err
				}
			case "remove": // Archive checks the daemon lock.
			default:
				return errors.New("launcher instances have no boot unit")
			}
		} else if c.External {
			if op != "up" && op != "remove" {
				return errors.New("use your supervisor to control this external service")
			}
		} else {
			if err := control(ctx, "daemon-reload"); err != nil {
				return err
			}
			if err := checkOverrides(ctx, store, c); err != nil {
				return err
			}
		}
		if op == "remove" {
			if !c.External && c.Account == "" {
				if err := control(ctx, "disable", "--now", c.Unit()); err != nil {
					return err
				}
			}
			path, err := store.Archive(c)
			if err != nil {
				return err
			}
			fmt.Println("Archived instance data at", path)
			if c.External || c.Account != "" {
				return nil
			}
			return control(ctx, "daemon-reload")
		}
		switch op {
		case "up", "start":
			return connect(ctx, c, t.client, op == "start")
		default:
			return instanceControl(ctx, c, op)
		}
	}
	return fmt.Errorf("unknown instance %q", args[1])
}

func add(store instance.Store, args []string) error {
	f := flag.NewFlagSet("add", flag.ContinueOnError)
	url := f.String("management-url", "https://api.netbird.io:443", "NetBird management URL")
	legacy := f.Bool("legacy-routing", false, "use the main Linux table")
	system := f.Bool("system", false, "register a managed systemd service")
	launch := f.Bool("launcher", false, "use the group-restricted Aviary launcher")
	external := f.Bool("external", false, "register without a systemd service")
	dry := f.Bool("dry-run", false, "preview the service without writing files")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("usage: aviary add [options] NAME")
	}
	if !*dry {
		lock, err := store.Lock()
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	c, err := store.PlanAvailable(f.Arg(0), *url, *legacy, func(n int) bool {
		f, err := instance.SlotLease(n)
		if err != nil {
			return errors.Is(err, syscall.EADDRINUSE)
		}
		f.Close()
		return false
	})
	if err != nil {
		return err
	}
	if *external && *launch || *system && (*external || *launch) {
		return errors.New("choose one of --launcher, --system or --external")
	}
	if !*external && !*system {
		err := checkLauncher(store)
		if err != nil && (*launch || !errors.Is(err, os.ErrNotExist)) {
			return err
		}
		c.Launcher = err == nil
	}
	c.External = *external || c.Launcher
	var uid string
	if !c.External {
		u, err := currentAccount()
		if err != nil {
			return err
		}
		c.Account = u.Username
		uid = u.Uid
	}
	if *dry {
		if c.Launcher {
			fmt.Println(launcher, c.Name)
			return nil
		}
		if c.External {
			fmt.Println("aviary service run", c.Name)
			return nil
		}
		fmt.Print(accountTemplate(c.Account, uid))
		return nil
	}
	if err := store.Add(c); err != nil {
		return err
	}
	if c.External && !c.Launcher {
		fmt.Printf("Start aviary service run %s under your supervisor, then run aviary up %s\n", c.Name, c.Name)
		return nil
	}
	fmt.Printf("Created %s (%s, UDP %d, %s). To connect, run aviary up %s\n", c.Name, c.Interface(), c.Port(), c.Manager(), c.Name)
	return nil
}

func foreground(ctx context.Context, store instance.Store, name string) error {
	all, err := store.List()
	if err != nil {
		return err
	}
	for _, c := range all {
		if c.Name != name {
			continue
		}
		if c.Launcher {
			return errors.New("use aviary start for launcher instances")
		}
		if account := os.Getenv("AVIARY_MANAGED_ACCOUNT"); account != "" {
			u, err := currentAccount()
			if err != nil || u.Username != account || u.Uid != os.Getenv("AVIARY_MANAGED_UID") || c.Account != account || c.External {
				return errors.New("instance is not registered to this service account")
			}
		}
		return store.RunDaemon(ctx, c, ip, nil)
	}
	return fmt.Errorf("unknown instance %q", name)
}

func connect(ctx context.Context, c instance.Config, client netbird.Client, startOnly bool) error {
	// Starting an advanced daemon can erase another manager's live routes.
	before, err := client.Status(ctx)
	if err != nil && c.External && !c.Launcher {
		return fmt.Errorf("start aviary service run %s with your supervisor first: %w", c.Name, err)
	}
	if !c.Legacy && (err != nil || (before.State != "Connected" && before.State != "Connecting")) {
		if err := guardTable(ctx); err != nil {
			return err
		}
	}
	if err != nil {
		if c.Launcher {
			if err := startLauncher(ctx, c.Name); err != nil {
				return err
			}
		} else if err := instanceControl(ctx, c, "start"); err != nil {
			return err
		}
	}
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		s, e := client.Status(ready)
		if e == nil && startOnly {
			return nil
		}
		if e == nil && s.State != "Connecting" {
			if s.State != "Connected" {
				if err := instance.GuardInterface(c.Interface()); err != nil {
					return err
				}
				if !c.Legacy {
					if err := guardTable(ctx); err != nil {
						return err
					}
				}
			}
			return client.Up(ctx, c.Profile(), c.Server, c.Interface(), c.Port())
		}
		select {
		case <-ready.Done():
			if c.Launcher {
				return fmt.Errorf("%s did not become ready. Check launcher permissions and the NetBird installation", c.Name)
			}
			if c.External {
				return fmt.Errorf("%s did not become ready, check the supervisor log", c.Name)
			}
			scope := ""
			if c.Account == "" {
				scope = "--user "
			}
			return fmt.Errorf("%s did not become ready. Check journalctl %s-u %s", c.Name, scope, c.Unit())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func printJSON(data any) error { return json.NewEncoder(os.Stdout).Encode(data) }
func table() *tabwriter.Writer { return tabwriter.NewWriter(os.Stdout, 1, 4, 3, ' ', 0) }
