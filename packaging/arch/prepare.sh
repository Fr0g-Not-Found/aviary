#!/usr/bin/env bash
# Run in a clean build directory containing aviary-X.Y.Z.tar.gz.
set -euo pipefail

[[ ${TAG:-} =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'Expected a stable vX.Y.Z tag' >&2; exit 1; }
[[ ${REPOSITORY:-} =~ ^[A-Za-z0-9_-]+/[A-Za-z0-9_-][A-Za-z0-9_.-]*$ ]] || { echo 'Expected owner/project' >&2; exit 1; }
[[ ${SPDX_LICENSE:-} =~ ^[A-Za-z0-9][A-Za-z0-9.+-]*$ ]] || { echo 'Set SPDX_LICENSE to the project license identifier' >&2; exit 1; }

version=${TAG#v}
archive="aviary-$version.tar.gz"
prefix="${REPOSITORY##*/}-$version"
tar -xOf "$archive" "$prefix/LICENSE" | grep . >/dev/null || { echo 'Release must include LICENSE' >&2; exit 1; }
tar -xOf "$archive" "$prefix/packaging/arch/aviary.install" >aviary.install
test -s aviary.install
sha=$(sha256sum "$archive")
sed -e "s|@VERSION@|$version|g" -e "s|@REPOSITORY@|$REPOSITORY|g" \
    -e "s|@SPDX@|$SPDX_LICENSE|g" -e "s|@SHA256@|${sha%% *}|g" \
    "$(dirname "$0")/PKGBUILD.in" >PKGBUILD

# Tests use isolated fake commands. The build container needs no live VPN.
makepkg --nodeps --cleanbuild --clean --noconfirm
makepkg --printsrcinfo >.SRCINFO
