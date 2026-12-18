// Package netbird controls a single instance through NetBird's official CLI.
// NetBird owns the identity, interactive sign-in, and tunnel lifecycle.
package netbird

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Client targets a dedicated Unix socket. StateDir is the same absolute
// directory supplied to this daemon, never the desktop configuration root.
type Client struct {
	Binary   string
	Address  string
	StateDir string
	observed bool
}

type DNSGroup struct {
	Domains []string `json:"domains"`
	Enabled bool     `json:"enabled"`
}

type Status struct {
	FQDN      string     `json:"fqdn,omitempty"`
	DNS       []DNSGroup `json:"dnsServers,omitempty"`
	Connected bool       `json:"connected"`
	State     string     `json:"state"`
	IP        string     `json:"ip"`
	Interface string     `json:"interface,omitempty"`
	Profile   string     `json:"profile,omitempty"`
	Peers     []Peer     `json:"peers"`
}

type Peer struct {
	FQDN   string `json:"fqdn"`
	IP     string `json:"netbirdIp"`
	IPv6   string `json:"netbirdIpv6,omitempty"`
	Status string `json:"status"`
}

func (p Peer) String() string {
	ip := p.IP
	if ip == "" || ip == "-" {
		ip = p.IPv6
	}
	return fmt.Sprintf("%s\t%s\t%s", TextField(p.FQDN), TextField(ip), TextField(p.Status))
}

// NetBird 0.85.1's SetFlagsFromEnvVars can override even explicit flags.
// Preserve the desktop environment for browser SSO while keeping inherited
// setup keys, socket addresses and profile overrides out of every invocation.
func (c Client) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	if !strings.HasPrefix(c.Address, "unix:///") || filepath.Clean(strings.TrimPrefix(c.Address, "unix://")) == "/" {
		return nil, errors.New("a dedicated absolute NetBird Unix socket address is required")
	}
	if c.observed {
		if len(args) != 2 || !(args[0] == "status" && args[1] == "--json" || args[0] == "networks" && args[1] == "list") {
			return nil, errors.New("observed sockets are read-only")
		}
	} else if !filepath.IsAbs(c.StateDir) || filepath.Clean(c.StateDir) == "/" {
		return nil, errors.New("an absolute NetBird instance state directory is required")
	}
	binary := c.Binary
	if binary == "" {
		binary = "/usr/bin/netbird"
	}
	// NetBird 0.85.1 silently redirects unix:///missing.sock to a single
	// system daemon, even for an explicit address. Require an existing socket
	// and use gRPC's unix:/absolute/path form to avoid discovery if it
	// disappears between this check and the child's dial.
	socket := strings.TrimPrefix(c.Address, "unix://")
	if filepath.Clean(socket) != socket {
		return nil, errors.New("expected a clean absolute socket path")
	}
	if c.observed {
		if err := checkObservedSocket(socket); err != nil {
			return nil, err
		}
	} else {
		info, err := os.Lstat(socket)
		if err != nil {
			return nil, fmt.Errorf("check daemon socket: %w", err)
		}
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("daemon address is not a Unix socket")
		}
	}
	cmd := exec.CommandContext(ctx, binary, append([]string{"--daemon-addr", "unix:" + socket}, args...)...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "NB_") && !strings.HasPrefix(v, "WT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	if !c.observed {
		cmd.Env = append(cmd.Env, "NB_STATE_DIR="+c.StateDir)
	}
	return cmd, nil
}

func (c Client) output(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, err := c.command(ctx, args...)
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("netbird %s: %w", args[0], err)
	}
	return out, nil
}

func (c Client) Status(ctx context.Context) (Status, error) {
	out, err := c.output(ctx, 8*time.Second, "status", "--json")
	if err != nil {
		return Status{}, err
	}
	var raw struct {
		FQDN       json.RawMessage `json:"fqdn"`
		DNS        json.RawMessage `json:"dnsServers"`
		State      string          `json:"daemonStatus"`
		IP         string          `json:"netbirdIp"`
		Interface  string          `json:"interfaceName"`
		Profile    string          `json:"profileName"`
		Management struct {
			Connected bool `json:"connected"`
		} `json:"management"`
		Peers struct {
			Details []Peer `json:"details"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return Status{}, fmt.Errorf("decode netbird status: %w", err)
	}
	if raw.State == "" {
		return Status{}, errors.New("netbird status is missing daemonStatus")
	}
	s := Status{
		Connected: raw.State == "Connected" && raw.Management.Connected,
		State:     raw.State, IP: raw.IP, Interface: raw.Interface,
		Profile: raw.Profile, Peers: raw.Peers.Details,
	}
	// Optional diagnostic fields must not prevent control of the tunnel
	// if a NetBird version reports a different DNS schema.
	if json.Unmarshal(raw.FQDN, &s.FQDN) != nil {
		s.FQDN = ""
	}
	if json.Unmarshal(raw.DNS, &s.DNS) != nil {
		s.DNS = nil
	}
	if s.Peers == nil {
		s.Peers = []Peer{}
	}
	if s.IP == "-" {
		s.IP = ""
	}
	if s.Interface == "" && s.Connected {
		s.Interface = localInterface(s.IP)
	}
	return s, nil
}

// Current NetBird status JSON omits the device name. Only report a device
// if the assigned address identifies a single local interface unambiguously.
func localInterface(cidr string) string {
	ip, err := netip.ParseAddr(strings.SplitN(cidr, "/", 2)[0])
	if err != nil {
		return ""
	}
	var name string
	devices, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, dev := range devices {
		addrs, err := dev.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if p, err := netip.ParsePrefix(addr.String()); err == nil && p.Addr() == ip {
				if name != "" && name != dev.Name {
					return ""
				}
				name = dev.Name
			}
		}
	}
	return name
}

func (c Client) Networks(ctx context.Context) (string, error) {
	out, err := c.output(ctx, 8*time.Second, "networks", "list")
	return string(out), err
}

// Up uses the daemon's generated profile IDs. On first use, NetBird creates
// the named profile. Subsequent calls select it without replacing its keys.
func (c Client) Up(ctx context.Context, profile, managementURL, iface string, port int) error {
	prefix, name, _ := strings.Cut(profile, "-")
	if (prefix != "aviary" && prefix != "nbfleet") || name == "" || strings.ContainsAny(name, "/\r\n\t ") {
		return errors.New("expected a named Aviary profile")
	}
	u, err := url.Parse(managementURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return errors.New("invalid NetBird management URL")
	}
	if iface == "" || len(iface) > 15 || strings.ContainsAny(iface, "/:\r\n\t ") || port < 1 || port > 65535 {
		return errors.New("invalid WireGuard interface or port")
	}
	// Calling up --profile while connected can disconnect a live session,
	// even when requesting the profile already in use.
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	if status.State == "Connected" || status.State == "Connecting" {
		if status.Profile != profile {
			return errors.New("a different or unreadable NetBird profile is active on this socket")
		}
		if !status.Connected {
			return errors.New("profile active but management is not connected yet")
		}
		return nil
	}

	cmd, err := c.command(ctx, "up", "--profile", profile, "--management-url", managementURL,
		"--interface-name", iface, "--wireguard-port", strconv.Itoa(port))
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("netbird up: %w", err)
	}
	return nil
}

// Down leaves the saved profile registered for the next connection.
func (c Client) Down(ctx context.Context) error {
	_, err := c.output(ctx, 25*time.Second, "down")
	return err
}
