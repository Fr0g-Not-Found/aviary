#!/usr/bin/env bash
# Exercise only a disposable network and a copy of NetBird with no file grants.
set -euo pipefail
cd "$(dirname "$0")/.."
test -x aviary
tmp=$(mktemp -d)
trap 'rm -f "$tmp/netbird"; rmdir "$tmp"' EXIT
cat /usr/bin/netbird >"$tmp/netbird"
chmod 700 "$tmp/netbird"
bwrap --unshare-all --die-with-parent --cap-add CAP_NET_ADMIN --cap-add CAP_NET_RAW \
    --cap-add CAP_NET_BIND_SERVICE --ro-bind /usr /usr --symlink usr/bin /bin \
    --symlink usr/lib /lib --symlink usr/lib /lib64 --dev /dev --proc /proc \
    --ro-bind /etc/passwd /etc/passwd --ro-bind /etc/group /etc/group \
    --ro-bind "$tmp/netbird" /usr/bin/netbird --ro-bind "$PWD/aviary" /aviary \
    --tmpfs /tmp --chdir /tmp --clearenv --setenv HOME /tmp/user --setenv PATH /:/usr/bin \
    unshare --user --map-current-user --net --keep-caps \
    setpriv --bounding-set=-all,+net_admin,+net_raw,+net_bind_service \
    --inh-caps=-all,+net_admin,+net_raw,+net_bind_service \
    --ambient-caps=-all,+net_admin,+net_raw,+net_bind_service --no-new-privs python3 - <<'PY'
import json, os, subprocess as sp, time
from pathlib import Path
def out(*args):
    return sp.check_output(args,text=True,timeout=12)
def caps(pid):
    return dict(line.split(":",1) for line in Path(f"/proc/{pid}/status").read_text().splitlines() if ":" in line)
assert os.getuid() != 0
assert not out("getcap","/usr/bin/netbird").strip()
assert [i["ifname"] for i in json.loads(out("ip","-j","link"))]==["lo"]
Path.home().mkdir(mode=0o700)
plain=["setpriv","--ambient-caps=-all","--inh-caps=-all"]
# The network namespace must belong to the user namespace in which the
# daemon has its capabilities. Checking CapEff alone cannot prove this.
out("ip","link","add","capcheck","type","dummy")
assert sp.run([*plain,"ip","link","set","capcheck","up"],capture_output=True).returncode != 0
out("ip","link","set","capcheck","up")
out("ip","link","delete","capcheck")
out(*plain,"aviary","add","lab")
account=out("id","-un").strip()
proc=sp.Popen(["aviary","service","run","lab"],env=dict(os.environ,AVIARY_MANAGED_ACCOUNT=account,AVIARY_MANAGED_UID=str(os.getuid())),
              stdout=sp.DEVNULL,stderr=sp.DEVNULL)
try:
    for _ in range(100):
        assert proc.poll() is None
        if (Path.home()/".local/state/aviary/instances/lab/daemon.sock").is_socket(): break
        time.sleep(0.1)
    assert os.readlink(f"/proc/{proc.pid}/exe")=="/usr/bin/netbird"
    status=caps(proc.pid)
    assert int(status["NoNewPrivs"])==1
    assert int(status["CapEff"],16)==0x3400
    assert int(status["CapBnd"],16)==0x3400
    rows=json.loads(out(*plain,"aviary","status","--json"))
    assert len(rows)==1 and not rows[0].get("error") and not rows[0]["connected"]
    assert not out("getcap","/usr/bin/netbird").strip()
    print("OK: non-root NetBird service has only the three expected capabilities, unprivileged CLI can read status")
finally:
    proc.terminate()
    proc.wait(timeout=10)
PY
