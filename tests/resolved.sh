#!/usr/bin/env bash
# Exercise the packaged rule on a private system bus and isolated links.
set -euo pipefail
cd "$(dirname "$0")/.."
exec unshare --map-auto --map-root-user --mount --net --pid --fork --mount-proc bash -eu <<'LAB'
set -o pipefail
mount --make-rprivate /
mount -t tmpfs tmpfs /run
mount -t tmpfs tmpfs /tmp
mkdir -p /run/{dbus,systemd/resolve} /tmp/{empty,rules}
chown systemd-resolve:systemd-resolve /run/systemd/resolve
mount --bind /tmp/empty /etc/polkit-1/rules.d
mount --bind /tmp/rules /usr/share/polkit-1/rules.d
cat > /tmp/passwd <<'PASSWD'
root:x:0:0::/:/bin/sh
lab:x:1000:1000::/:/bin/sh
other:x:1001:1001::/:/bin/sh
PASSWD
awk -F: '$3 > 0 && $3 < 1000' /etc/passwd >>/tmp/passwd
cat > /tmp/group <<'GROUP'
root:x:0:
lab:x:1000:
other:x:1001:
aviary:x:29541:lab
GROUP
awk -F: '$3 > 0 && $3 < 1000 && $1 != "aviary"' /etc/group >>/tmp/group
mount --bind /tmp/passwd /etc/passwd
mount --bind /tmp/group /etc/group
unset DBUS_SESSION_BUS_ADDRESS DBUS_SYSTEM_BUS_ADDRESS XDG_RUNTIME_DIR
ip link set lo up
dbus-daemon --system --fork --nopidfile --nosyslog
/usr/lib/polkit-1/polkitd >/tmp/polkit.log 2>&1 &
/usr/lib/systemd/systemd-resolved >/tmp/resolved.log 2>&1 &
trap 'tail /tmp/polkit.log /tmp/resolved.log' ERR
for service in org.freedesktop.PolicyKit1 org.freedesktop.resolve1; do
    for i in {1..60}; do
        if busctl --system status "$service" >/dev/null 2>&1; then break; fi
        sleep 0.1
    done
    busctl --system status "$service" >/dev/null
done
caps=+net_admin,+net_raw,+net_bind_service
member=(setpriv --reuid=1000 --regid=1000 --init-groups --no-new-privs
        --bounding-set=-all,"$caps" --inh-caps=-all,"$caps" --ambient-caps=-all,"$caps")
other=(setpriv --reuid=1001 --regid=1001 --init-groups --no-new-privs)
deny() {
    if "$@" 2>/tmp/error; then echo "Unexpected success: $*"; exit 1; fi
    grep -Eiq 'access denied|authentication' /tmp/error || { cat /tmp/error; exit 1; }
}
add_link() {
    ip link add "avi$1" type dummy
    ip addr add "192.0.2.$1/32" dev "avi$1"
    ip link set "avi$1" up
}
add_link 1
add_link 2
# Use the same noninteractive resolve1.Link methods as NetBird.
link() {
    local index path
    index=$(ip -o link show dev "avi$1" | cut -d: -f1)
    path=$(busctl call org.freedesktop.resolve1 /org/freedesktop/resolve1 \
        org.freedesktop.resolve1.Manager GetLink i "$index" | cut -d'"' -f2)
    shift
    "${member[@]}" busctl --allow-interactive-authorization=no call \
        org.freedesktop.resolve1 "$path" org.freedesktop.resolve1.Link "$@"
}
deny link 1 SetDNS 'a(iay)' 1 2 4 192 0 2 1
cp packaging/arch/aviary.rules /tmp/rules/50-aviary.rules
for i in {1..50}; do
    if link 1 SetDNS 'a(iay)' 1 2 4 192 0 2 1 2>/tmp/error; then break; fi
    sleep 0.1
done
deny "${other[@]}" resolvectl --no-ask-password dns avi2 192.0.2.2
deny "${member[@]}" resolvectl --no-ask-password llmnr avi1 no
# Two different local DNS servers answer only for their own domain.
python3 -u - <<'PY' &
import select, socket, struct
listeners = {}
for n in (1, 2):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind((f"192.0.2.{n}", 53))
    listeners[s] = n
open("/tmp/listening", "w").close()
while True:
    for s in select.select(list(listeners), [], [])[0]:
        msg, addr = s.recvfrom(4096)
        n = listeners[s]
        q = b"\x04peer\x04lab" + str(n).encode() + b"\x04test\0\0\1\0\1"
        if msg[12:].startswith(q):
            ans = b"\xc0\x0c" + struct.pack("!HHIH", 1, 1, 0, 4)
            ip = socket.inet_aton(f"198.51.100.{n}")
            s.sendto(msg[:2] + struct.pack("!HHHHH", 0x8180, 1, 1, 0, 0) + q + ans + ip, addr)
PY
for i in {1..50}; do [[ -e /tmp/listening ]] && break; sleep 0.1; done
test -e /tmp/listening
configure() {
    link "$1" SetDNS 'a(iay)' 1 2 4 192 0 2 "$1"
    link "$1" SetDNSSEC s no
    link "$1" SetDNSOverTLS s no
    link "$1" SetDefaultRoute b false
    link "$1" SetDomains 'a(sb)' 1 "lab$1.test" true
    "${member[@]}" resolvectl --no-ask-password flush-caches
}
query() {
    timeout 6 resolvectl --cache=no -4 query "peer.lab$1.test" | grep -F "198.51.100.$1"
}
configure 1
configure 2
query 1
query 2
link 1 Revert
query 2
configure 1
query 1
query 2
echo 'OK: member DNS, separate domains, revert and reconnect, nonmember and unrelated action denied'
LAB
