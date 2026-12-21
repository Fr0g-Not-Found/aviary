# Aviary

Connect to multiple [NetBird](https://netbird.io) networks at the same time on Linux.

Aviary switches the official NetBird UI between running instances without disconnecting your other tunnels. It also checks for overlapping routes and private DNS domains.

![Aviary status and instance picker showing lab, staging and studio](docs/images/aviary-connections.png)

## Contents

- [Installation](#installation)
- [CLI launcher](#cli-launcher)
  - [Switch an existing instance](#switch-an-existing-instance)
- [Connect to multiple networks](#connect-to-multiple-networks)
- [Use the NetBird UI](#use-the-netbird-ui)
- [Check routes and private DNS](#check-routes-and-private-dns)
- [Manage instances](#manage-instances)
- [Inspect existing NetBird services](#inspect-existing-netbird-services)
- [Build and test](#build-and-test)
- [License](#license)

## Installation

Aviary requires Linux, iproute2 and the NetBird CLI. Install the official NetBird desktop client if you want to use `aviary ui`. Choose the CLI launcher for on-demand use or a service manager for automatic startup.

### Arch Linux

Install [aviary](https://aur.archlinux.org/packages/aviary) from the AUR with your preferred helper.

| Helper | Command |
| --- | --- |
| yay | `yay -S aviary` |
| paru | `paru -S aviary` |

The `netbird-bin` package provides the required NetBird CLI. For the official desktop client, install `netbird-ui-bin` as well.

To install without an AUR helper, [build the package with makepkg](packaging/arch/README.md#install-from-a-release).

### Other Linux distributions

See [Build and test](#build-and-test) for the source build and package requirements. With another init system, register an instance using `aviary add --external NAME` and have your service manager run `aviary service run NAME` with the required network permissions.

## CLI launcher

The launcher starts NetBird under your Linux account without calling systemd or asking for administrator approval on each start. Check `aviary help` for `--launcher` before following these steps. Version 0.1.0 predates this option.

The package must provide a root-owned launcher restricted to the `aviary` group. Only add trusted users. Members can affect routes, firewall rules and DNS for the entire computer. On the first `aviary up` or `aviary start`, the CLI requests administrator approval through polkit to add the calling account. Cancelling leaves the instance registered and disconnected. On systems without a graphical authentication agent, an administrator can add the user manually. Run this from the intended account on systems with `usermod`.

```sh
sudo usermod -aG aviary "$(id -un)"
```

Aviary uses `sg` or a compatible `newgrp` to start the launcher before your next login. If these are unavailable, log out completely and log back in. Confirm that `id -nG` includes `aviary` after a fresh login. Run Aviary as your normal user. Use `aviary add --launcher lab` to require the launcher. Plain `aviary add lab` selects it automatically when installed with the default state directory. Without the launcher it registers a systemd instance. Use `--system` to request systemd explicitly or `--external` for a separate service manager.

Run `aviary up lab` to start and connect. NetBird may still require browser sign-in. The launcher replaces itself with NetBird. It provides no automatic restart or boot service. Depending on login policy, logging out may terminate the daemon. Use `aviary status` to see the manager for each instance.

On hosts using systemd-resolved, the Arch package lets members of the `aviary` group configure DNS on any network interface and flush the system DNS cache. This applies to all processes running as a member. The launcher does not require a systemd service. Other resolvers use NetBird’s native integration and the host’s permissions. Check [private DNS](#private-dns) before relying on private hostnames.

### Switch an existing instance

Installing an update preserves each instance’s current manager. To switch your own systemd instance, first check `aviary status`. Disabling startup and stopping a service can require administrator approval and interrupt remote access. Use a local session. Skip the first two commands if the service is already disabled and stopped.

```sh
aviary disable lab
aviary stop lab
aviary service use-launcher lab
aviary up lab
aviary status
```

The conversion preserves the instance name, management address, keys and routing mode. It refuses active or boot-enabled units. The account’s systemd template remains available for other managed instances. Group access and systemd account approval are separate.

## Connect to multiple networks

Each instance has its own NetBird profile, WireGuard interface and UDP port. The examples call them `lab` and `studio`. Use up to 24 lowercase letters, digits or hyphens, starting with a letter.

> **Already running NetBird?** [Inspect the existing service](#inspect-existing-netbird-services) before connecting. Only one instance can use NetBird’s advanced routing table (7120) at a time. If another service uses it, start with `aviary add --legacy-routing lab` instead of `aviary add lab`. Changing VPN routes can interrupt remote access.

### Start the first instance

The default is NetBird Cloud. For a self-hosted network, add `--management-url https://vpn.example.org` before the instance name, using your server’s URL.

```sh
aviary add lab
aviary up lab
```

For a systemd instance, the first time you run `aviary up`, your desktop asks for administrator approval to set up the NetBird service. You may see a second prompt to start it.

Sign in through your browser. NetBird registers a new peer using the profile `aviary-lab`.

### Add a second instance

Use `--legacy-routing` for additional instances. They install routes in the main Linux routing table and leave the first instance’s advanced routing table alone.

```sh
aviary add --legacy-routing studio
aviary up studio
```

Sign in to the second network, then run `aviary status`. Both instances should show `true` under `CONNECTED`, each with its own interface. Try reaching a resource on each network.

## Use the NetBird UI

Open the client with `aviary ui lab` if it isn’t running. Before switching instances, turn on **Stay Connected After Quitting** in the NetBird UI under **Settings → General**. Aviary checks this setting so the current tunnel stays connected when it closes the client.

![NetBird UI General settings with Stay Connected After Quitting enabled](docs/images/netbird-general.png)

If you opened NetBird outside Aviary, choose **Quit NetBird** from the tray after enabling the setting. [Closing the window only hides it](https://docs.netbird.io/client/desktop-app).

Run `aviary ui` to choose a running instance by name or number. To switch directly to `studio`, include its name.

```sh
aviary ui studio
```

Aviary relaunches the client for `studio`. Both tunnels stay up, and the **Peers** and **Resources** tabs now show the second network. Use `aviary ui lab` to switch back. The profile menu inside NetBird changes the account on the current instance.

## Check routes and private DNS

Run `aviary doctor` for connection status, routing conflicts and DNS warnings. Use `aviary routes` to list selected NetBird resources or `aviary conflicts` to compare them with Linux’s IPv4 and IPv6 routes.

### Routing conflicts

If `lab` and `studio` both advertise `192.168.1.0/24`, a finding such as `192.168.1.1 via avi1` shows which interface Linux chose for that sample address. Match the interface to its instance with `aviary status`.

A more specific route can send traffic for another device through a different interface. Check the device’s actual address.

```sh
ip route get 192.168.1.20
```

The interface follows `dev` in the output. If Linux selects the wrong VPN, open that instance in the NetBird UI, disable the overlapping resource under **Resources** and repeat the lookup.

### Private DNS

If a device responds by IP address but not by name, check the DNS findings in `aviary doctor`.

| Finding | What to check |
| --- | --- |
| `dns_missing` | Check the VPN’s DNS server and domain. If you use a separate resolver, check that it forwards private names to NetBird. |
| `dns_overlap` | Two instances share a domain, use nested domains or both advertise default DNS servers. Confirm which network should answer. |
| `dns_unverified` | Aviary can’t verify the resolver settings. For a local forwarder such as dnsmasq, check its private domain rules. |

These checks read local configuration without sending DNS queries or changing connections. Use `aviary doctor --json` for the same findings in scripts.

## Manage instances

Replace `NAME` with an instance name from `aviary list`.

| Command | Result |
| --- | --- |
| `aviary peers NAME` | List peers on the network. |
| `aviary start NAME` | Start a launcher daemon without requesting sign-in. |
| `aviary down NAME` | Disconnect and leave the service running. |
| `aviary up NAME` | Start the managed service if needed and reconnect with the saved profile. |
| `aviary stop NAME` | Stop the NetBird service for this instance. |
| `aviary enable NAME` | Start the service at boot. |
| `aviary disable NAME` | Disable startup at boot without stopping the service. |
| `aviary remove NAME` | Archive the instance locally. The peer stays registered in NetBird. |

### Start at boot

For systemd instances, to start both services at boot, run `aviary enable lab` and `aviary enable studio`. To connect automatically, also turn on **Connect on Startup** in the NetBird UI for each instance.

Linux may ask for administrator approval when you start, stop, enable or disable a service. Use `aviary down` and `aviary up` to disconnect and reconnect while the service keeps running.

### Remove an instance

For a launcher instance, run `aviary stop NAME` before removal. If you enabled startup at boot, run `aviary disable NAME` before `aviary remove NAME`. For an external instance, stop it through your service manager first.

Managed instances store profiles and sockets in `~/.local/state/aviary/instances`. The adjacent `archive` directory contains removed profiles, including private keys. Keep archives private and redact sensitive log entries before sharing.

### Troubleshooting

- **Launcher unavailable.** Check `id -nG`, `ls -l /usr/lib/aviary/aviary-launch` and `getcap /usr/lib/aviary/aviary-launch`. A filesystem mounted with `nosuid` or a session with `NoNewPrivileges` may block file capabilities. Check the [package permissions](packaging/arch/README.md#launcher-permissions).
- **Systemd service won’t start.** Check the log for that instance, for example `journalctl -u "aviary-$(id -un)@lab.service"`. Aviary checks for an occupied interface and refuses to start a second advanced instance while table 7120 is in use.
- **Firewall rule doesn’t match.** Run `aviary status` to find the interface. Aviary allocates interface names and UDP ports in pairs starting with `avi1` and 52821, then `avi2` and 52822. Rules that expect NetBird’s usual `wt0` may need updating.

## Inspect existing NetBird services

Use `--observe` to inspect a running service without importing or controlling it. For NetBird’s default Linux socket, run the following command.

```sh
aviary doctor --observe system=/var/run/netbird.sock
```

For a custom socket, use the absolute path from the service’s `--daemon-addr` setting. The socket and its directory must belong to you or root. The directory must prevent writes by other users and groups.

Repeat `--observe` to compare several services. Aviary checks only the sockets you specify. The option also works with `list`, `status`, `peers`, `routes` and `conflicts`. JSON output can include private addresses, peer names and DNS domains.

## Build and test

From the project directory, build with Go 1.23 or later.

```sh
go build -trimpath -o aviary ./cmd/aviary
./aviary help
go test ./...
go vet ./...
```

The local build can inspect existing services and run externally managed instances. Aviary expects the NetBird CLI at `/usr/bin/netbird`.

For launcher packages, build `CGO_ENABLED=0 go build -trimpath -o aviary-launch ./cmd/aviary-launch`. The package manager must apply [launcher permissions](packaging/arch/README.md#launcher-permissions) on installation and upgrade. The helper uses local account and group records, the account’s default state directory, Linux ambient capabilities, procfs, `/usr/bin/ip` and `/usr/bin/netbird`.

Package the binary as root-owned `/usr/bin/aviary`. For systemd-resolved, install the [DNS policy](packaging/arch/aviary.rules) as `/usr/share/polkit-1/rules.d/50-aviary.rules` for both launcher and service instances. The default setup uses polkit and `setpriv` from util-linux. See [Network permissions](packaging/arch/README.md#network-permissions) for the capabilities required by the daemon.

UI switching requires `/usr/bin/netbird-ui`, a graphical session with a private `XDG_RUNTIME_DIR`, session D-Bus, `gdbus` from GLib, `ss` and Linux pidfd support. The CLI and desktop integration were tested with NetBird 0.85.1.

### Offline tests

The integration tests require Bubblewrap, Python 3, iproute2, util-linux, libcap and the NetBird CLI. They run in isolated network namespaces and exercise daemon startup, profile separation, crash recovery and network permissions.

```sh
bash tests/offline.sh
bash tests/daemon-permissions.sh
```

The launcher test requires subordinate UID and GID ranges for `unshare --map-auto`. It creates a private root and network namespace and exercises group restrictions, migration, startup and shutdown with real NetBird daemons. It uses the Arch package script and filesystem layout.

```sh
go build -o .build/aviary ./cmd/aviary
CGO_ENABLED=0 go build -o .build/aviary-launch ./cmd/aviary-launch
bash tests/launcher.sh
```

Run `node tests/policy.js` with Node.js to check the polkit rule against simulated callers. Run `bash tests/resolved.sh` on Arch to verify the policy with real polkit and systemd-resolved processes on a private D-Bus and two isolated DNS domains. See the [Arch packaging guide](packaging/arch/README.md) for release builds and AUR publication.

## License

[MIT](LICENSE)
