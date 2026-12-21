#!/usr/bin/env bash
# File capabilities exist only on a temporary filesystem in a new user namespace.
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ -z ${AVIARY_TEST_PACKAGE:-} ]]; then test -x .build/aviary && test -x .build/aviary-launch; fi
exec unshare --map-auto --map-root-user --mount --net --pid --fork --mount-proc bash -eu <<'SANDBOX'
mount --make-rprivate /
mount -t tmpfs tmpfs /tmp
mkdir -p /tmp/{real,proc,dev,etc,home/lab,usr/lib/aviary,tmp}
mount --bind /usr /tmp/real
mount -o remount,bind,ro /tmp/real
install -m755 /usr/bin/netbird /tmp/netbird
mount --bind /tmp/netbird /tmp/real/bin/netbird
mount --bind /proc /tmp/proc
for f in null random urandom; do touch /tmp/dev/$f; mount --bind /dev/$f /tmp/dev/$f; done
ln -s /real/lib /tmp/lib
ln -s /real/lib /tmp/lib64
ln -s /real/bin /tmp/bin
ln -s /real/bin /tmp/usr/bin
ln -s /real/bin /tmp/usr/sbin
ln -s /real/lib /tmp/usr/lib64
find /usr/lib -maxdepth 1 \( -name "*.so*" -o -name "python3*" \) -printf "/real/lib/%f\0" | xargs -0 ln -sf -t /tmp/usr/lib/
echo 'root:x:0:0::/root:/bin/sh
lab:x:1000:1000::/home/lab:/bin/sh
other:x:1001:1001::/home/other:/bin/sh' >/tmp/etc/passwd
echo 'root:x:0:
lab:x:1000:
other:x:1001:' >/tmp/etc/group
echo 'SYS_GID_MIN 1499
SYS_GID_MAX 1500' >/tmp/etc/login.defs
chown 1000:1000 /tmp/home/lab
chmod 700 /tmp/home/lab
chmod 1777 /tmp/tmp
helper=/usr/lib/aviary/aviary-launch
if [[ -n ${AVIARY_TEST_PACKAGE:-} ]]; then
    bsdtar -xOf "$AVIARY_TEST_PACKAGE" usr/bin/aviary >/tmp/aviary
    bsdtar -xOf "$AVIARY_TEST_PACKAGE" usr/lib/aviary/aviary-launch >"/tmp$helper"
    bsdtar -xOf "$AVIARY_TEST_PACKAGE" .INSTALL >/tmp/install
    chmod 755 /tmp/aviary
else
    install -m755 .build/aviary /tmp/aviary
    install -m700 .build/aviary-launch "/tmp$helper"
    cp packaging/arch/aviary.install /tmp/install
fi
chroot /tmp /usr/bin/env -i PATH=/usr/bin:/bin /bin/bash -ec '
    source /install
    post_install
    getent group aviary
    setcap -r /usr/lib/aviary/aviary-launch
    post_upgrade
'
# Mirror the distribution's newgrp in the disposable UID namespace.
install -m4755 /usr/bin/newgrp /tmp/newgrp
mount --bind /tmp/newgrp /tmp/real/bin/newgrp
# Simulate a declined request without access to the desktop auth agent.
printf '#!/bin/sh\nexit 126\n' >/tmp/deny
chmod +x /tmp/deny
mount --bind /tmp/deny /tmp/real/bin/pkexec
# Only the migration test may query the old system manager.
cat >/tmp/systemctl <<'CONTROL'
#!/bin/sh
test "$*" = "--system show --property=ActiveState,UnitFileState,LoadState aviary-lab@old.service" || exit 10
cat /tmp/state
CONTROL
chmod +x /tmp/systemctl
mount --bind /tmp/systemctl /tmp/real/bin/systemctl
exec chroot /tmp /usr/bin/env -i HOME=/home/lab PATH=/usr/bin:/bin /usr/bin/python3 - <<'PY'
import json, os, signal, subprocess as sp, time
from pathlib import Path
helper="/usr/lib/aviary/aviary-launch"
def run(*args,allow=True,member=True,env=None):
    r=sp.run(["setpriv","--reuid=1000","--regid=1000","--init-groups" if member else "--clear-groups","/usr/bin/env",*args],
             env=env,text=True,capture_output=True,timeout=40)
    assert (r.returncode==0)==allow,(args,r)
    return r.stdout if allow else r.stderr
assert [x["ifname"] for x in json.loads(sp.check_output(["ip","-j","link"]))]==["lo"]
assert not sp.check_output(["getcap","/usr/bin/netbird","/aviary"])
assert "denied" in run(helper,"lab",member=False,allow=False).lower()
run("/aviary","add","lab",member=False)
assert "enrollment failed" in run("/aviary","start","lab",member=False,allow=False)
assert "lab" not in sp.check_output(["getent","group","aviary"],text=True)
for uid in ["","0","999","65534","1000x"]:
    assert sp.run(["/aviary","service","enroll"],env=dict(os.environ,PKEXEC_UID=uid),capture_output=True).returncode!=0
assert sp.run(["/aviary","service","enroll","other"],env=dict(os.environ,PKEXEC_UID="1000"),capture_output=True).returncode!=0
sp.check_call(["/aviary","service","enroll"],env=dict(os.environ,PKEXEC_UID="1000"))
assert sp.check_output(["getent","group","aviary"],text=True).strip().endswith(":lab")
run("/aviary","start","lab",member=False)
run("/aviary","stop","lab",member=False)
print("OK: denied request, caller-only enrollment and launch before next login",flush=True)
assert "unknown" in run(helper,"missing",allow=False)
for args in [["../lab"],["lab","--config","foo"],["--help"]]:
    assert "expected one" in run(helper,*args,allow=False)
run("/aviary","add","--legacy-routing","--launcher","second")
run("/aviary","add","--legacy-routing","--external","external")
assert "not registered" in run(helper,"external",allow=False)
print("OK: access, names, arguments, registration and external-service boundary",flush=True)
base=Path("/home/lab/.local/state/aviary/instances")
run("/aviary","add","--system","--legacy-routing","old")
old=base/"old"
identity=(old/"default.json").read_bytes()
before=(old/"instance.json").read_bytes()
for active,enabled in (("active","disabled"),("inactive","enabled"),("inactive","disabled")):
    Path("/tmp/state").write_text(f"ActiveState={active}\nUnitFileState={enabled}\nLoadState=loaded\n")
    allowed=active=="inactive" and enabled=="disabled"
    run("/aviary","service","use-launcher","old",allow=allowed)
    if not allowed: assert (old/"instance.json").read_bytes()==before
assert (old/"default.json").read_bytes()==identity
assert json.loads((old/"instance.json").read_bytes())["launcher"]
run("/aviary","remove","old")
print("OK: explicit migration preserves identity and refuses active or enabled services",flush=True)
registration=base/"lab/instance.json"
registration.chmod(0o644)
assert "private" in run("/aviary","start","lab",allow=False)
registration.chmod(0o600)
sp.check_call(["setcap","-r",helper])
assert "cap_net_admin" in run("/aviary","start","lab",allow=False).lower()
sp.check_call(["setcap","cap_net_admin,cap_net_raw,cap_net_bind_service+ep",helper])
config=base/"lab/default.json"
config.chmod(0o644)
assert "private" in run(helper,"lab",allow=False)
config.chmod(0o600)
sp.check_call(["ip","link","add","avi1","type","dummy"])
assert "already exists" in run(helper,"lab",allow=False)
sp.check_call(["ip","link","delete","avi1"])
sp.check_call(["ip","route","add","blackhole","192.0.2.0/24","table","7120"])
assert "7120" in run(helper,"lab",allow=False)
sp.check_call(["ip","route","del","blackhole","192.0.2.0/24","table","7120"])
print("OK: private file, occupied device and routing table checks",flush=True)
for n in ["lab","second"]:
    run("/aviary","start",n,env=dict(os.environ,NB_DAEMON_ADDR="unix:///tmp/other.sock",NB_LOG_LEVEL="error",AVIARY_TEST_TOKEN="not-for-child"))
    assert "already running" in run(helper,n,allow=False)
    assert (base/n/"daemon.sock").is_socket()
    assert not Path("/tmp/other.sock").exists()
    assert "locked" in run("/aviary","remove",n,allow=False)
rows=json.loads(run("/aviary","status","--json"))
assert len([r for r in rows if r["state"] not in ("Stopped","Unavailable")])==2,rows
daemons=[]
for p in Path("/proc").glob("[0-9]*"):
    cmd=(p/"cmdline").read_bytes().split(b"\0")
    assert cmd[0]!=os.fsencode(helper)
    if cmd[:3]!=[b"/usr/bin/netbird",b"service",b"run"]:continue
    daemons.append(p)
    st=dict(line.split(":",1) for line in (p/"status").read_text().splitlines() if ":" in line)
    assert int(st["NoNewPrivs"])==1 and int(st["Uid"].split()[0])==1000
    for k in ["CapEff","CapPrm","CapInh","CapAmb"]:assert int(st[k],16)==0x3400,st[k]
assert len(daemons)==2,daemons
print("OK: two non-root daemons, no supervisor, exact capability sets and no_new_privs",flush=True)
for n in ["lab","second"]:
    run("/aviary","stop",n)
    run("/aviary","remove",n)
assert not sp.check_output(["getcap","/usr/bin/netbird","/aviary"])
print("OK: stop, archive and unchanged NetBird and CLI permissions")
# Exercise the ordinary up command in a namespace without outbound networking.
run("/aviary","add","--management-url","https://127.0.0.1:1","offline")
proc=sp.Popen(["setpriv","--reuid=1000","--regid=1000","--groups=1500","/usr/bin/env","/aviary","up","offline"],
              start_new_session=True,stdout=sp.DEVNULL,stderr=sp.DEVNULL)
try:
    for _ in range(100):
        if (base/"offline/daemon.sock").is_socket():break
        time.sleep(.1)
    row,=json.loads(run("/aviary","status","--json","offline"))
    assert row["manager"]=="launcher" and row["state"] not in ("Stopped","Unavailable"),row
finally:
    if proc.poll() is None: os.killpg(proc.pid,signal.SIGTERM)
    proc.wait(timeout=10)
run("/aviary","stop","offline")
print("OK: aviary up starts the launcher directly without an available system manager")
PY
SANDBOX
