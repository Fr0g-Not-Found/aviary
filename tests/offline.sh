#!/usr/bin/env bash
# Each run gets a new network namespace and a private filesystem. Never run
# the Python snippets outside the sandbox.
set -euo pipefail
cd "$(dirname "$0")/.."
test -x aviary
sandbox=(
    bwrap --unshare-all --die-with-parent --ro-bind /usr /usr
    --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib /lib64
    --ro-bind /etc/passwd /etc/passwd --ro-bind /etc/group /etc/group
    --dev /dev --proc /proc --tmpfs /tmp --ro-bind "$PWD/aviary" /aviary
    --clearenv --setenv PATH /usr/bin --setenv HOME /tmp/u --chdir /tmp
)

# iproute2 requires admin rights for this fixture. Grant them only to this
# throwaway namespace. No NetBird process should start while it is occupied.
"${sandbox[@]}" --uid 0 --gid 0 --cap-add CAP_NET_ADMIN python3 - <<'PY'
import json
import subprocess
from pathlib import Path

def output(*args):
    return subprocess.check_output(args, text=True, timeout=10)

def refused(name, reason):
    check = subprocess.run(["/aviary", "service", "run", name], capture_output=True, text=True, timeout=5)
    assert check.returncode != 0 and reason in check.stderr, check

assert [i["ifname"] for i in json.loads(output("ip", "-j", "link"))] == ["lo"]
Path.home().mkdir(mode=0o700)
output("/aviary", "add", "--external", "work")
output("/aviary", "add", "--external", "--legacy-routing", "other")
output("ip", "-4", "route", "add", "blackhole", "192.0.2.0/24", "table", "7120")
route = ["ip", "-4", "route", "show", "table", "7120"]
before = output(*route)
assert "192.0.2.0/24" in before
refused("work", "7120")
assert output(*route) == before, "busy routing table was modified"
output("ip", "link", "add", "avi2", "type", "dummy")
device = ["ip", "-j", "link", "show", "avi2"]
before_link = json.loads(output(*device))
refused("other", "avi2")
assert json.loads(output(*device)) == before_link, "existing interface was modified"
print("OK: occupied routing table and existing interface preserved on direct service starts")
PY

exec "${sandbox[@]}" python3 - <<'PY'
import json
import os
import shlex
import socket
import subprocess
import time
from contextlib import ExitStack
from pathlib import Path

home = Path.home()
home.mkdir(mode=0o700)
units = home / ".config/systemd/user"
root = home / ".local/state/aviary/instances"
modes = {"work": "advanced", "home": "legacy", "standalone": "legacy"}

def output(*args):
    return subprocess.check_output(args, text=True, timeout=15)

def service(name):
    assert not units.exists(), "a user service was created"
    env = os.environ.copy()
    if name == "standalone":
        return ["/aviary", "service", "run", name], env

    # Run the system template's command without installing a host unit.
    unit = output("/aviary", "service", "template")
    for line in unit.splitlines():
        if line.startswith("Environment="):
            key, value = line.removeprefix("Environment=").split("=", 1)
            env[key] = value
        if line.startswith("ExecStart="):
            cmd = shlex.split(line.removeprefix("ExecStart=").replace("%i", name))
    assert cmd == ["/usr/bin/aviary", "service", "run", name], cmd
    cmd[0] = "/aviary"
    return cmd, env

def nb(name, *args):
    return output("netbird", "--daemon-addr", "unix://" + str(root / name / "daemon.sock"), *args)

def statuses():
    rows = json.loads(output("/aviary", "status", "--json"))
    print([(r["name"], r["state"], r["routing_mode"]) for r in rows])
    assert {r["name"]: r["routing_mode"] for r in rows} == modes, rows
    assert all(not r.get("error") and r["state"] in ("Idle", "NeedsLogin", "Disconnected") for r in rows), rows

def stop(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)
            raise

def start(stack, name):
    cmd, env = service(name)
    log = stack.enter_context(open(name + ".log", "a+"))
    process = subprocess.Popen(cmd, env=env, stdout=log, stderr=log)
    stack.callback(stop, process)
    for _ in range(100):
        if process.poll() is not None:
            log.seek(0)
            raise RuntimeError(log.read()[-500:])
        # A crash can leave a socket file with no listener. Wait for a real
        # connection before asking the NetBird CLI to query its state.
        with socket.socket(socket.AF_UNIX) as sock:
            sock.settimeout(1)
            try:
                sock.connect(str(root / name / "daemon.sock"))
                return process
            except (FileNotFoundError, ConnectionRefusedError):
                time.sleep(0.1)
    raise RuntimeError(f"{name} daemon socket is not listening")

assert [i["ifname"] for i in json.loads(output("ip", "-j", "link"))] == ["lo"]
print("Real client", output("netbird", "version").strip(), "in offline namespace")
output("/aviary", "add", "work")
output("/aviary", "add", "--legacy-routing", "home")
output("/aviary", "add", "--external", "--legacy-routing", "standalone")
with ExitStack() as stack:
    daemons = {name: start(stack, name) for name in modes}
    statuses()
    # Simulate an independent state tree in the same network namespace.
    # A pre-registered slot colliding with the first user's must fail.
    other = dict(os.environ, XDG_STATE_HOME="/tmp/other-state")
    allocated = subprocess.check_output(["/aviary", "add", "guest"], env=other, text=True)
    assert "avi4" in allocated, allocated
    blocked = subprocess.run(["/aviary","service","run","guest"], env=other,
                             text=True, capture_output=True, timeout=5)
    assert blocked.returncode == 78 and "7120" in blocked.stderr, blocked
    config = Path("/tmp/other-state/aviary/instances/guest/instance.json")
    item = json.loads(config.read_text())
    item.update(slot=1, legacy_routing=True)
    config.write_text(json.dumps(item))
    blocked = subprocess.run(["/aviary","service","run","guest"], env=other,
                             text=True, capture_output=True, timeout=5)
    assert blocked.returncode == 78 and "slot-1" in blocked.stderr, blocked
    print("OK: separate registrations respect active slot and table reservations")
    for name in modes:
        nb(name, "profile", "add", "aviary-" + name)
    for name in modes:
        profiles = nb(name, "profile", "list")
        for other in modes:
            assert ("aviary-" + other in profiles) == (other == name), profiles

    cmd, env = service("standalone")
    duplicate = subprocess.run(cmd, env=env, capture_output=True, text=True, timeout=5)
    assert duplicate.returncode != 0 and "already running" in duplicate.stderr.lower(), duplicate
    assert daemons["standalone"].poll() is None
    statuses()

    stop(daemons["home"])
    daemons["home"] = start(stack, "home")
    assert "aviary-home" in nb("home", "profile", "list")
    for name in ("work", "standalone"):
        daemons[name].kill()
        daemons[name].wait(timeout=5)
        daemons[name] = start(stack, name)
        assert "aviary-" + name in nb(name, "profile", "list")
        statuses()
    print("OK: managed and external daemons, duplicate refusal, independent profiles and crash recovery")
PY
