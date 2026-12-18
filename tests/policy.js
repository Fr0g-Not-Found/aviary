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
const user = {user: "alice", isInGroup: () => true};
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
check(true, daemon, dns);
check(false, user, dns);
check(false, {...daemon, user:"bob"}, dns);
check(false, {...daemon, no_new_privileges:false}, dns);
check(false, {...daemon, system_unit:"user-1000.service"}, dns);
check(false, daemon, "org.freedesktop.resolve1.set-llmnr");
check(false, daemon, "org.freedesktop.systemd1.manage-unit-files");
console.log("OK: only DNS for a matching daemon, no service management grants");
