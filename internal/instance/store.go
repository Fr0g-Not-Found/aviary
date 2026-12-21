// Package instance owns only the local profiles and services
// registered by Aviary. NetBird keeps its keys inside each private directory.
package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type Store struct{ Root, UnitDir string }

// Open keeps existing registrations together. Splitting the store could let
// two daemons claim the same routing table, interface or port.
func Open(state, units string) (Store, error) {
	current := Store{Root: filepath.Join(state, "aviary"), UnitDir: units}
	previous := Store{Root: filepath.Join(state, "nbfleet"), UnitDir: units}
	old, err := previous.List()
	if err != nil || len(old) == 0 {
		return current, err
	}
	registered, err := current.List()
	if err != nil {
		return Store{}, err
	}
	if len(registered) > 0 {
		return Store{}, errors.New("both aviary and nbfleet contain registrations, refusing to mix them")
	}
	return previous, nil
}

type Config struct {
	previousLayout bool   // Derived from the store, never from instance.json.
	Name           string `json:"name"`
	Server         string `json:"management_url"`
	Slot           int    `json:"slot"`
	Account        string `json:"service_account,omitempty"`
	Launcher       bool   `json:"launcher,omitempty"` // Also external so older CLIs never create a second service.
	External       bool   `json:"external,omitempty"`
	Legacy         bool   `json:"legacy_routing"`
}

// Older registrations record whether the original unit had a routing guard.
type registration struct {
	Config
	RoutingGuard bool `json:"routing_guard,omitempty"`
}

func (c Config) prefix() string {
	if c.previousLayout {
		return "nbfleet"
	}
	return "aviary"
}
func (c Config) Manager() string {
	switch {
	case c.Launcher:
		return "launcher"
	case c.External:
		return "external"
	case c.Account != "":
		return "systemd"
	default:
		return "systemd-user"
	}
}

func (c Config) Interface() string { return fmt.Sprintf("%s%d", c.prefix()[:3], c.Slot) }
func (c Config) Port() int         { return 52820 + c.Slot }
func (c Config) Unit() string {
	if c.Account != "" {
		return "aviary-" + c.Account + "@" + c.Name + ".service"
	}
	return c.Profile() + ".service"
}
func (c Config) Profile() string         { return c.prefix() + "-" + c.Name }
func (s Store) State(c Config) string    { return filepath.Join(s.Root, "instances", c.Name) }
func (s Store) Address(c Config) string  { return "unix://" + filepath.Join(s.State(c), "daemon.sock") }
func (s Store) unitFile(c Config) string { return filepath.Join(s.UnitDir, c.Unit()) }

var accountRE = regexp.MustCompile("^[a-z_][a-z0-9_-]{0,31}$")

func ValidAccount(name string) bool { return accountRE.MatchString(name) && name != "root" }

var nameRE = regexp.MustCompile("^[a-z][a-z0-9-]{0,23}$")

func ValidName(name string) bool { return nameRE.MatchString(name) }
func (s Store) validate(c Config) error {
	if c.Launcher && !c.External {
		return errors.New("launcher registration requires external mode")
	}
	if c.Account != "" && (c.External || !ValidAccount(c.Account)) {
		return errors.New("invalid system service account")
	}
	if !ValidName(c.Name) || c.Slot < 1 || c.Slot > 255 {
		return errors.New("invalid instance name or slot (use 1-24 lowercase letters, digits or dashes, starting with a letter)")
	}
	u, err := url.Parse(c.Server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(c.Server, " \t\n\r") {
		return errors.New("management URL must be HTTPS without credentials, query or fragment")
	}
	if !filepath.IsAbs(s.Root) || !filepath.IsAbs(s.UnitDir) || strings.ContainsAny(s.Root+s.UnitDir, "\n\r\x00") {
		return errors.New("invalid storage directory")
	}
	if len(strings.TrimPrefix(s.Address(c), "unix://")) >= 108 {
		return errors.New("instance path exceeds Linux socket length")
	}
	return nil
}

func privateDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%s must be a private directory owned by you", path)
	}
	return nil
}

// Lock serializes lifecycle operations, including allocation and service changes.
func (s Store) Lock() (*os.File, error) {
	if err := os.MkdirAll(s.Root, 0700); err != nil {
		return nil, err
	}
	if err := privateDir(s.Root); err != nil {
		return nil, err
	}
	f, err := os.Open(s.Root)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another lifecycle operation may be running: %w", err)
	}
	return f, nil
}

func (s Store) List() ([]Config, error) {
	root := filepath.Join(s.Root, "instances")
	if err := privateDir(s.Root); errors.Is(err, os.ErrNotExist) {
		return []Config{}, nil
	} else if err != nil {
		return nil, err
	}
	if err := privateDir(root); errors.Is(err, os.ErrNotExist) {
		return []Config{}, nil
	} else if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := []Config{}
	slots := map[int]bool{}
	advanced := false
	for _, e := range entries {
		path := filepath.Join(root, e.Name())
		if err := privateDir(path); err != nil {
			return nil, err
		}
		c := Config{previousLayout: filepath.Base(s.Root) == "nbfleet"}
		raw, err := os.ReadFile(filepath.Join(path, "instance.json"))
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &c) != nil || c.Name != e.Name() || s.validate(c) != nil || slots[c.Slot] || (!c.Legacy && advanced) {
			return nil, fmt.Errorf("invalid or conflicting instance %q", e.Name())
		}
		slots[c.Slot] = true
		advanced = advanced || !c.Legacy
		out = append(out, c)
	}
	return out, nil
}

func (s Store) Plan(name, server string, legacy bool) (Config, error) {
	return s.PlanAvailable(name, server, legacy, nil)
}
func (s Store) PlanAvailable(name, server string, legacy bool, busy func(int) bool) (Config, error) {
	c := Config{Name: name, Server: server, Slot: 1, Legacy: legacy, previousLayout: filepath.Base(s.Root) == "nbfleet"}
	all, err := s.List()
	if err != nil {
		return c, err
	}
	used := map[int]bool{}
	for _, a := range all {
		if a.Name == name {
			return c, fmt.Errorf("instance %q already exists", name)
		}
		if !legacy && !a.Legacy {
			return c, fmt.Errorf("%s already uses Linux table 7120. Specify --legacy-routing for %s", a.Name, name)
		}
		used[a.Slot] = true
	}
	for c.Slot <= 255 && (used[c.Slot] || busy != nil && busy(c.Slot)) {
		c.Slot++
	}
	return c, s.validate(c)
}

func (s Store) Add(c Config) error {
	if err := s.validate(c); err != nil {
		return err
	}

	dir := s.State(c)
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	// Only roll back files we created, never an existing instance or its keys.
	success := false
	defer func() {
		if !success {
			os.Remove(filepath.Join(dir, "instance.json"))
			os.Remove(filepath.Join(dir, "default.json"))
			os.Remove(dir)
		}
	}()
	raw, _ := json.MarshalIndent(registration{Config: c, RoutingGuard: !c.Legacy}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "instance.json"), append(raw, '\n'), 0600); err != nil {
		return err
	}
	// An absent default lets NetBird copy the legacy system identity on first start.
	if err := os.WriteFile(filepath.Join(dir, "default.json"), []byte("{\"DisableAutoConnect\":true}\n"), 0600); err != nil {
		return err
	}
	if !c.External && c.Account == "" {
		if err := s.createUnit(c); err != nil {
			return err
		}
	}
	success = true
	return nil
}

// Archive preserves all peer keys and leaves remote registration alone.
func (s Store) Archive(c Config) (string, error) {
	if err := s.CheckUnit(c); err != nil {
		return "", err
	}
	lock, err := s.LockInstance(c)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	dest := filepath.Join(s.Root, "archive", c.Name+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return "", err
	}
	if err := privateDir(filepath.Dir(dest)); err != nil {
		return "", err
	}
	if err := os.Rename(s.State(c), dest); err != nil {
		return "", err
	}
	if c.External || c.Account != "" {
		return dest, nil
	}
	if err := os.Remove(s.unitFile(c)); err != nil {
		return "", errors.Join(err, os.Rename(dest, s.State(c)))
	}
	return dest, nil
}

// UseLauncher updates only the registration under both lifecycle locks.
// Preserve profile files, keys, slot, routing mode and management address.
func (s Store) UseLauncher(c Config) error {
	lock, err := s.LockInstance(c)
	if err != nil {
		return err
	}
	defer lock.Close()
	c.Account = ""
	c.External, c.Launcher = true, true
	data, err := json.MarshalIndent(registration{Config: c, RoutingGuard: !c.Legacy}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.State(c), ".registration-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.State(c), "instance.json"))
}
