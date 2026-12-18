package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func (s Store) UnitText(c Config) string {
	binary, err := os.Executable()
	if err != nil {
		return ""
	}
	return s.unitForBinary(c, binary)
}

func (s Store) unitForBinary(c Config, binary string) string {
	if !filepath.IsAbs(binary) || strings.ContainsAny(binary, "\n\r$") || strings.HasSuffix(binary, " (deleted)") {
		return ""
	}
	return fmt.Sprintf(`[Unit]
Description=NetBird instance %s (%s)

[Service]
Type=simple
UMask=0077
Environment=%s
ExecStart=%s service run %s
Restart=on-failure
RestartPreventExitStatus=78
RestartSec=5

[Install]
WantedBy=default.target
`, c.Name, c.prefix(), quote("XDG_STATE_HOME="+filepath.Dir(s.Root)), quote(binary), c.Name)
}

func (s Store) createUnit(c Config) error {
	if err := os.MkdirAll(s.UnitDir, 0700); err != nil {
		return err
	}
	text := s.UnitText(c)
	if text == "" {
		return errors.New("cannot determine a safe Aviary executable path")
	}
	f, err := os.OpenFile(s.unitFile(c), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(text)
	err = errors.Join(werr, f.Close())
	if err != nil {
		os.Remove(s.unitFile(c))
		return err
	}
	return nil
}

// A package can replace a local build at a different path. Recognize only
// an otherwise identical unit. Never run the executable from the old file.
func (s Store) relocatedUnit(c Config, data string) bool {
	_, tail, ok := strings.Cut(data, "\nExecStart=")
	if !ok {
		return false
	}
	line, _, _ := strings.Cut(tail, "\n")
	token, ok := strings.CutSuffix(line, " service run "+c.Name)
	if !ok {
		return false
	}
	quoted, err := strconv.Unquote(token)
	if err != nil {
		return false
	}
	old := strings.ReplaceAll(quoted, "%%", "%")
	return filepath.Base(old) == "aviary" && filepath.Clean(old) == old && data == s.unitForBinary(c, old)
}

var ErrOldUnit = errors.New("old service definition")

func (s Store) CheckUnit(c Config) error {
	if err := s.validate(c); err != nil || c.External || c.Account != "" {
		return err
	}
	path := s.unitFile(c)
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("unsafe service file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) > 0 && string(data) == s.UnitText(c) {
		return nil
	}
	var reg registration
	raw, err := os.ReadFile(filepath.Join(s.State(c), "instance.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		return err
	}
	condition := ""
	if reg.RoutingGuard && !c.Legacy {
		condition = "ExecCondition=:/usr/bin/sh -c " + quote(tableGuard) + "\n"
	}
	if s.relocatedUnit(c, string(data)) || string(data) == s.oldUnitText(c, condition) {
		return fmt.Errorf("%w, run aviary service migrate %s", ErrOldUnit, c.Name)
	}
	return errors.New("unexpected service definition, refusing to change it")
}

// Migrate replaces only known templates under the lifecycle lock.
func (s Store) Migrate(c Config) error {
	if c.External || c.Account != "" {
		return errors.New("external service has no unit")
	}
	if err := s.CheckUnit(c); !errors.Is(err, ErrOldUnit) {
		return err
	}
	text := s.UnitText(c)
	if text == "" {
		return errors.New("cannot determine a safe Aviary executable path")
	}
	f, err := os.CreateTemp(s.UnitDir, ".aviary-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.unitFile(c))
}

func quote(s string) string {
	return `"` + strings.NewReplacer("%", "%%", `\`, `\\`, `"`, `\"`, "\t", `\t`).Replace(s) + `"`
}

// Frozen pre-runner formats, used only to identify unmodified old units.
const tableGuard = `for family in -4 -6; do ` +
	`rules=$(/usr/bin/ip -N "$family" rule show table 7120) || exit 1; ` +
	`routes=$(/usr/bin/ip -N -o "$family" route show table all) || exit 1; ` +
	`case "$routes " in *" table 7120"[[:space:]]*|*" table netbird"[[:space:]]*) rules=busy;; esac; ` +
	`if [ -n "$rules" ]; then echo "NetBird table 7120 is in use ($family), refusing to start" >&2; exit 1; fi; done`

func (s Store) oldUnitText(c Config, condition string) string {
	dir := s.State(c)
	// The ':' executable prefix disables systemd's shell-style variable substitution.
	return fmt.Sprintf(`[Unit]
Description=NetBird instance %s (%s)

[Service]
Type=simple
UMask=0077
Environment=%s
Environment=NB_USE_LEGACY_ROUTING=%t
Environment=NB_NFTABLES_TABLE=%s_%d
Environment=NB_FWMARK_BASE=0x%x
Environment=NB_DISABLE_SSH_CONFIG=true
UnsetEnvironment=NB_CONFIG WT_CONFIG NB_DAEMON_ADDR WT_DAEMON_ADDR NB_PROFILE WT_PROFILE NB_SETUP_KEY WT_SETUP_KEY NB_MANAGEMENT_URL WT_MANAGEMENT_URL NB_DNS_STATE_FILE NB_SKIP_SOCKET_MARK NB_INTERFACE_NAME WT_INTERFACE_NAME NB_WIREGUARD_PORT WT_WIREGUARD_PORT
Environment=%s
%sExecStart=:/usr/bin/netbird service run --config %s --daemon-addr %s --log-file console
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`, c.Name, c.prefix(), quote("NB_STATE_DIR="+dir), c.Legacy, c.prefix(), c.Slot, 0x20000+c.Slot*256, quote("NB_UNCLEAN_SHUTDOWN_RESOLV_FILE="+filepath.Join(dir, "resolv.conf")), condition, quote(filepath.Join(dir, "default.json")), quote(s.Address(c)))
}
