import { mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PolicyEngine } from "../src/policy.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const dir = mkdtempSync(join(tmpdir(), "policy-creds-"));
const POLICY = `default: ask
rules:
  - match: "deny-me*"
    action: deny
  - match: "ask-me*"
    action: ask
  - match: "investigator *"
    action: allow
    creds: [ANTHROPIC_API_KEY]
    profiles: [workco]
  - match: "anyprofile *"
    action: allow
    creds: [A, B]
  - match: "cat **"
    action: allow
`;
const file = join(dir, "policy.yaml");
writeFileSync(file, POLICY);
const engine = new PolicyEngine(file);
ok("L0: the fixture policy lints clean", engine.lintErrors().length === 0, engine.lintErrors().join("; "));

const sel = (...credentials: string[]) => ({ credentials, profile: "workco" });
const cases: [string, string, Parameters<PolicyEngine["evaluate"]>[1], string][] = [
  ["D1: allow rule without creds, credential-free request", "cat x", {}, "allow"],
  ["D2: allow rule without creds, empty credential list", "cat x", { credentials: [], profile: "workco" }, "allow"],
  ["D3: allow rule without creds, credentialed request asks", "cat x", sel("ANTHROPIC_API_KEY"), "ask"],
  ["D4: listed cred and listed profile allows", "investigator run", sel("ANTHROPIC_API_KEY"), "allow"],
  ["D5: unlisted cred asks", "investigator run", sel("FLY_TOKEN"), "ask"],
  ["D6: listed cred plus an unlisted one asks", "investigator run", sel("ANTHROPIC_API_KEY", "FLY_TOKEN"), "ask"],
  ["D7: unlisted profile asks", "investigator run", { credentials: ["ANTHROPIC_API_KEY"], profile: "personal" }, "ask"],
  ["D8: missing profile asks when profiles is set", "investigator run", { credentials: ["ANTHROPIC_API_KEY"] }, "ask"],
  ["D9: no profiles field accepts any profile", "anyprofile x", { credentials: ["B", "A"], profile: "oss" }, "allow"],
  ["D10: deny rule is unchanged by creds", "deny-me", sel("A"), "deny"],
  ["D11: ask rule is unchanged by creds", "ask-me", sel("A"), "ask"],
  ["D12: default is unchanged by creds", "unmatched", sel("A"), "ask"],
];
for (const [name, cmd, req, want] of cases) {
  const got = engine.evaluate(cmd, req);
  ok(name, got === want, `got ${got}, want ${want}`);
}

engine.addAllowRule("printenv *");
engine.addAllowRule("investigator *");
ok("A1: allow-always rule runs a credential-free request", engine.evaluate("printenv X") === "allow");
ok("A2: allow-always rule never grants credentials", engine.evaluate("printenv X", sel("A")) === "ask");
ok("A3: allow-always rule does not shadow a file rule that grants the cred", engine.evaluate("investigator run", sel("ANTHROPIC_API_KEY")) === "allow");
ok("A4: allow-always rule does not widen a file rule's cred list", engine.evaluate("investigator run", sel("FLY_TOKEN")) === "ask");

const lintOf = (rule: string) => engine.lintCandidate(`default: ask\nrules:\n${rule}`);
const rejected = (rule: string, needle: string) => {
  const r = lintOf(rule);
  return !r.ok && r.errors.some((e) => e.includes(needle));
};
ok("V1: a wildcard cred is rejected", rejected(`  - match: "x"\n    action: allow\n    creds: ["GH_*"]\n`, "wildcard"));
ok("V2: a wildcard profile is rejected", rejected(`  - match: "x"\n    action: allow\n    creds: [A]\n    profiles: ["*"]\n`, "wildcard"));
ok("V3: a ? wildcard is rejected", rejected(`  - match: "x"\n    action: allow\n    creds: ["A?"]\n`, "wildcard"));
ok("V4: an empty name is rejected", rejected(`  - match: "x"\n    action: allow\n    creds: [""]\n`, "empty"));
ok("V5: a bare string instead of a list is rejected", rejected(`  - match: "x"\n    action: allow\n    creds: A\n`, "list of exact names"));
ok("V6: creds on a deny rule are rejected", rejected(`  - match: "x"\n    action: deny\n    creds: [A]\n`, "only allowed on allow rules"));
ok("V7: profiles on an ask rule are rejected", rejected(`  - match: "x"\n    action: ask\n    profiles: [workco]\n`, "only allowed on allow rules"));
ok("V8: well-formed creds and profiles pass", lintOf(`  - match: "x"\n    action: allow\n    creds: [A]\n    profiles: [workco]\n`).ok);

writeFileSync(file, POLICY + `  - match: "y"\n    action: allow\n    creds: ["*"]\n`);
ok("V9: a live reload with a wildcard cred is refused and the last good policy stays", engine.reloadNow().ok === false && engine.evaluate("investigator run", sel("ANTHROPIC_API_KEY")) === "allow");

rmSync(dir, { recursive: true, force: true });
const expected = 26;
console.log(`${n} assertions executed (expected ${expected}), ${failed} failed`);
process.exit(n === expected && failed === 0 ? 0 : 1);
