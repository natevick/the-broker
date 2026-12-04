import { execIntakeError } from "../src/sudo.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

for (const command of ["HOME=/home/agentrun", "A=b", "=x", "/srv/agent/x=y/bin", "--fresh-dir", "--setenv", "-q", "-"]) {
  ok(`refused command: ${command}`, execIntakeError({ command, args: ["badger", "faults", "list"] }) !== null);
}
for (const command of ["badger", "/usr/bin/gh", "rwx", "git", "python3", "a-b", "x.y_z"]) {
  ok(`allowed command: ${command}`, execIntakeError({ command, args: [] }) === null);
}
ok("an equals sign or leading dash in an argument is fine", execIntakeError({ command: "rwx", args: ["--output=/srv/agent/x", "-q", "A=b"] }) === null);
ok("a request with no command (write, policy, aws login) is unaffected", execIntakeError({}) === null);

console.log(`\n${n} assertions executed, ${failed} failed`);
process.exit(failed ? 1 : 0);
