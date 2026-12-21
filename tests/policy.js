// Run with node tests/policy.js from the source root.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
let evaluate;
vm.runInNewContext(fs.readFileSync("packaging/arch/aviary.rules", "utf8"), {
  polkit: {addRule: rule => { evaluate = rule; }, Result: {YES: "allow"}}
});
const service = "aviary-alice@lab.service";
const manager = "org.freedesktop.systemd1.manage-units";
const dns = "org.freedesktop.resolve1.set-dns-servers";
const user = {user: "alice", isInGroup: group => group === "wheel"};
const member = {...user, isInGroup: group => group === "aviary"};
const daemon = {...user, system_unit: service, no_new_privileges: true};
function check(expected, subject, id, unit, verb) {
  const action = {id, lookup: key => ({unit, verb})[key]};
  assert.equal(evaluate(action, subject), expected ? "allow" : undefined);
}
for (const verb of ["start", "stop"]) {
  check(false, user, manager, service, verb);
  check(false, {user: "bob"}, manager, service, verb);
  for (const unit of ["aviary-alice@.service", "aviary-alice@lab.socket",
                      "aviary-alice@lab.service.extra", "sshd.service", undefined])
    check(false, user, manager, unit, verb);
}
for (const verb of ["set-property", "restart", "enable", undefined])
  check(false, user, manager, service, verb);
for (const operation of ["set-dns-servers", "set-domains", "set-default-route",
                         "set-dnssec", "set-dns-over-tls", "revert", "flush-caches"]) {
  const id = "org.freedesktop.resolve1." + operation;
  check(true, daemon, id);
  check(true, member, id);
  check(true, {...member, system_unit:"user-1000.service", no_new_privileges:false}, id);
  check(false, user, id);
  check(false, {...member, user:"root"}, id);
}
for (const id of [dns + "-extra", "org.freedesktop.resolve1.set-llmnr",
                  "org.freedesktop.resolve1.dump-cache", "org.freedesktop.resolve1.set-mdns",
                  "org.freedesktop.systemd1.manage-unit-files", manager])
  check(false, member, id, service, "start");
check(false, user, dns);
check(false, {...daemon, user:"bob"}, dns);
check(false, {...daemon, no_new_privileges:false}, dns);
check(false, {...daemon, system_unit:"user-1000.service"}, dns);
check(false, daemon, "org.freedesktop.resolve1.set-llmnr");
check(false, daemon, "org.freedesktop.systemd1.manage-unit-files");
console.log("OK: DNS allowlist for launcher group and matching services, no service management grants");
