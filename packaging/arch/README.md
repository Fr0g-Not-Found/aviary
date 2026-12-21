# Aviary on Arch Linux

The Arch package includes the Aviary CLI, a group-restricted launcher and a polkit rule for systemd-resolved. The desktop client is optional.

## Contents

- [Install from a release](#install-from-a-release)
- [Launcher permissions](#launcher-permissions)
- [Network permissions](#network-permissions)
- [Build a release](#build-a-release)
- [Review the package](#review-the-package)
- [Publish to the AUR](#publish-to-the-aur)

## Install from a release

For releases with a successful Arch build, the workflow provides the same package recipe used for the AUR.

1. Install `base-devel` and the NetBird CLI. The AUR package `netbird-bin` provides `netbird`.
2. Sign in to GitHub and open **Actions → Arch stable release** in the Aviary repository.
3. Choose the run for the release tag and [download the `aur-recipe` artifact](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/download-workflow-artifacts). Extract the ZIP file.
4. Review `PKGBUILD` and `aviary.install`. Check the source URL and release version, then run the following commands as your normal user in the extracted directory.

```sh
makepkg -si
aviary help
```

The artifact contains a build recipe. `makepkg` downloads the tagged source, checks its SHA-256 digest, runs the Go tests and asks pacman to install the package.

## Launcher permissions

The package creates the `aviary` system group if absent. Review its members if the group already exists. The install and upgrade script assigns `/usr/lib/aviary/aviary-launch` to `root:aviary`, sets mode `0750`, then applies `cap_net_bind_service,cap_net_admin,cap_net_raw+ep`. Only this helper receives file capabilities. The CLI, desktop client and NetBird executable retain their existing permissions.

Follow [CLI launcher setup](../../README.md#cli-launcher) for group membership and migration. Check the packaged helper after upgrades.

```sh
stat -c '%U:%G %a' /usr/lib/aviary/aviary-launch
getcap /usr/lib/aviary/aviary-launch
```

Expect `root:aviary 750` and the three listed capabilities. The launcher accepts one registered name and runs the fixed NetBird daemon command as the caller. Network capabilities pass to the daemon through the Linux ambient set. It can pass these privileges to child processes. Approve only users trusted with the host network.

To withdraw access, stop the account’s launcher instances and remove the account with `sudo gpasswd -d USER aviary`. End its existing sessions. Running processes retain their group memberships until they exit. Review systemd approvals separately.

## Network permissions

Aviary leaves the NetBird executable unchanged. File capabilities and polkit rules from other packages remain in effect. Check `getcap /usr/bin/netbird` and review the package that owns any existing permission hooks.

For systemd instances, when you first run `aviary up` or `aviary enable`, `pkexec` requests approval for a systemd template under `/etc/systemd/system`. Only approve accounts you trust to manage routes, firewall rules and DNS for the whole computer.

An administrator can also run `sudo /usr/bin/aviary service authorize alex` for the Linux account `alex`. This creates `aviary-alex@.service`. The installed binary must be root-owned. The service checks the account name and numeric UID at startup. Use a regular account with the default state directory. Each additional Linux account requires separate approval.

The [service configuration](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html) limits the service to `CAP_NET_ADMIN`, `CAP_NET_RAW` and `CAP_NET_BIND_SERVICE`. The system service checks the instance, drops ambient privileges for route lookups and replaces itself with NetBird. Normal CLI and desktop use receives no capabilities from Aviary. Service management follows the host’s administrator policy.

The [polkit rule](https://man.archlinux.org/man/polkit.8.en) allows members of the `aviary` group to update systemd-resolved without another password prompt. Any process running under a member account can set DNS servers, domains, the DNS default route, DNSSEC and DNS over TLS on any interface, revert interface settings and flush the system DNS cache. The same actions are allowed for a matching system service with `NoNewPrivileges` even when its account is outside the group. Service management still requires the host’s normal authorization.

Verify private DNS by resolving a peer name on each network. Run `bash tests/resolved.sh` on an Arch development machine with subordinate UID and GID mappings, D-Bus, polkit, systemd-resolved and Python to test two private domains in an isolated network. The test uses local DNS responders and does not connect to a NetBird account.

Before removing the package or retiring an account, disable and stop each instance. Check `systemctl list-units 'aviary-alex@*'` and `systemctl list-unit-files 'aviary-alex@*'` for remaining services. Run `sudo /usr/bin/aviary service revoke alex` and confirm the account is gone from `aviary service approvals`. Removing the template leaves the account’s profiles intact. Do this before reusing a username or UID.

## Build a release

The build and AUR publication jobs are disabled by default. To enable builds, make sure GitHub can serve the tagged source archive publicly and the repository includes the MIT license. Set the repository variables `SPDX_LICENSE` to `MIT` and `ARCH_BUILD_ENABLED` to `true`. Leave `AUR_PUBLISH_ENABLED` unset for the first build.

Publish a stable GitHub release with a tag in the form `vX.Y.Z`. The workflow downloads the source archive, calculates its SHA-256 checksum and runs `makepkg` as an unprivileged user in an Arch container. The build runs the Go tests and uploads `PKGBUILD`, `.SRCINFO` and `aviary.install` as the `aur-recipe` artifact.

## Review the package

Check the package name, source URL, version, license and checksum in the generated files. The container skips dependency checks. Review the generated recipe and package with `namcap`, then verify the runtime dependencies on a clean Arch system. Check which permissions the NetBird executable has after installation and after an upgrade. Some Arch providers declare an unversioned `netbird` dependency. Confirm compatibility with the installed client, including the routing and firewall settings tested with 0.85.1.

Run `AVIARY_TEST_PACKAGE=/absolute/path/to/package.pkg.tar.zst bash tests/launcher.sh` from the project root to test a local package in isolation.

Run `node tests/policy.js` to check DNS and service authorization against simulated subjects. On a clean system, test first-use approval, denial and separate Linux accounts. Verify that the service has the expected capabilities and the shared executable retains its original permissions across NetBird upgrades.

Test sign-in with two accounts, route selection, DNS resolution and NetBird UI switching. Repeat the network checks after a service restart and a fresh login.

## Publish to the AUR

Check that the `aviary` package name is available or already belongs to you. Configure a [required reviewer](https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments) for the GitHub environment named `aur`. Restrict the environment to release tags matching `v*` and verify that the approval rule is active before enabling publication.

Set `AUR_GIT_NAME` and `AUR_GIT_EMAIL` to the identity you want on public package commits. Store the dedicated SSH private key in the `AUR_SSH_KEY` environment secret and the verified AUR SSH host keys in `AUR_KNOWN_HOSTS`.

For the first AUR submission, review `PKGBUILD`, `.SRCINFO` and `aviary.install` from the build artifact and [submit the package](https://wiki.archlinux.org/title/AUR_submission_guidelines) under your AUR account. Verify that the new listing points to this repository.

Set `AUR_PUBLISH_ENABLED` to `true` for subsequent stable releases. Review the new artifact and confirm that the version is newer than the current AUR package before approving the publish job. The job submits `PKGBUILD`, `.SRCINFO` and `aviary.install`.
