// With no site config (the public copy's default) the read classifier trusts
// no work profile and no Fly app. Run with BROKER_SITE_CONFIG pointing at a
// missing file; test/run_all.sh does.
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { loadSite, SITE, siteSummary } from "../src/site.ts";
import { READ_TOOLS, readOnlyReason, type ReadRequest } from "../src/readclass.ts";

let failures = 0, n = 0;
const ok = (name: string, cond: boolean, detail = "") => { n++; if (!cond) failures++; console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${cond ? "" : `  — ${detail}`}`); };
const why = (line: string, req: ReadRequest) => JSON.stringify(readOnlyReason(line.split(" "), req));
const refused = (line: string, req: ReadRequest) => why(line, req).includes('"refused"');

ok("M1: the test runs with a missing site file", SITE.source === null && SITE.workProfile === null && SITE.flyApps.length === 0, JSON.stringify(SITE));
ok("M2: the startup line says nothing is trusted", siteSummary().includes("no work profile or Fly app is trusted"), siteSummary());
for (const [tool, line, cred] of [["crunchy", "crunchy info", "CB_API_KEY"], ["badger", "badger projects list", "HONEYBADGER_AUTH_TOKEN"], ["flyio", "flyio status -a x", "FLY_TOKEN"]] as const) {
  ok(`M3: ${tool} trusts no profile`, JSON.stringify(READ_TOOLS.get(tool)?.profiles) === "[]", JSON.stringify(READ_TOOLS.get(tool)?.profiles));
  for (const profile of ["personal", "oss", "work", "selected"]) ok(`M4: ${line} with ${cred} on ${profile} is refused`, refused(line, { credentials: [cred], profile, policyTrustsBare: true }), why(line, { credentials: [cred], profile, policyTrustsBare: true }));
}
ok("M5: gh trusts only personal and oss", JSON.stringify(READ_TOOLS.get("gh")?.profiles) === '["personal","oss"]', JSON.stringify(READ_TOOLS.get("gh")?.profiles));
ok("M6: the refusal names the missing config", why("crunchy info", { credentials: ["CB_API_KEY"], profile: "personal" }).includes("config/site.json"));
ok("M7: a flyio read is refused and the reason names the missing config", why("flyio status -a x", { credentials: ["FLY_TOKEN"], profile: "work", policyTrustsBare: true }).includes("config/site.json"), why("flyio status -a x", { credentials: ["FLY_TOKEN"], profile: "work", policyTrustsBare: true }));

const dir = fs.mkdtempSync(path.join(os.tmpdir(), "site-"));
const write = (body: string) => { const f = path.join(dir, `s${n}.json`); fs.writeFileSync(f, body); return f; };
const throws = (body: string, needle: string) => { try { loadSite(write(body)); return false; } catch (e) { return String((e as Error).message).includes(needle); } };
ok("L1: malformed JSON throws and names the file", throws("{nope", dir));
ok("L2: a non-object throws", throws("[]", "expected an object"));
ok("L3: a bad work profile name throws", throws('{"workProfile":"Bad Name","flyApps":[]}', "workProfile"));
ok("L4: a bad Fly app name throws", throws('{"workProfile":"w","flyApps":["ok","../x"]}', "flyApps"));
ok("L5: a directory throws and names it", (() => { try { loadSite(dir); return false; } catch (e) { return String((e as Error).message).startsWith(dir); } })());
const good = loadSite(write('{"workProfile":"w","flyApps":["a","b"]}'));
ok("L6: a good file loads with its source", good.workProfile === "w" && good.flyApps.join() === "a,b" && good.source !== null, JSON.stringify(good));
fs.rmSync(dir, { recursive: true, force: true });

console.log(`\n${n} assertions executed (expected 26), ${failures} failed`);
if (failures || n !== 26) process.exit(1);
