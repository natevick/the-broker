import { existsSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  ALERTS_KEEP, ALERT_TEXT_MAX, CALLER_LIMIT, DEVICE_CODE_TTL_MS, GLOBAL_LIMIT, LIMIT_WINDOW_MS,
  AlertStore, DeviceCodes, alertPeer, callerKey,
} from "../src/alerts.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const dir = mkdtempSync(join(tmpdir(), "alerts-"));
const file = join(dir, "run", "alerts.jsonl");
let clock = Date.parse("2026-11-05T12:00:00.000Z");
const peer = { id: "abcd1234", status: "verified" as const };
const store = (path = file) => new AlertStore(path, () => clock);
let secondId = "";

{
  const s = store();
  const a = s.add({ text: "first", peer }, "k1");
  ok("S1: an alert gets a generated id", a.ok && /^[0-9a-f]{10}$/.test(a.entry.id), JSON.stringify(a));
  ok("S2: it carries the timestamp, text, caller label and starts unread", a.ok && a.entry.at === "2026-11-05T12:00:00.000Z" && a.entry.text === "first" && a.entry.peer.id === "abcd1234" && a.entry.read === false);
  const second = s.add({ text: "second", peer }, "k1");
  secondId = second.ok ? second.entry.id : "";
  ok("S3: two alerts get different ids", a.ok && second.ok && a.entry.id !== second.entry.id);
  const long = s.add({ text: "y".repeat(ALERT_TEXT_MAX + 500), peer }, "k1");
  ok("S7: text is capped at the limit", long.ok && long.entry.text.length === ALERT_TEXT_MAX && long.entry.text.endsWith("…"));
  const stored = readFileSync(file, "utf-8").trim().split("\n").map((l) => JSON.parse(l));
  ok("S8: every entry is on disk", stored.length === 3 && stored[0].text === "first");
  ok("S9: the file is 0600", (statSync(file).mode & 0o777) === 0o600);
  ok("S10: list returns copies, not the live entries", (() => { s.list()[0]!.read = true; return s.list()[0]!.read === false; })());
}

{
  const s = store();
  ok("P1: a new store reads the entries back after a restart", s.list().length === 3 && s.list()[1]!.id === secondId);
  ok("P2: dismiss marks one read and keeps it", s.dismiss(secondId) && s.list().find((e) => e.id === secondId)!.read === true && s.list().length === 3);
  ok("P3: dismissing an unknown id is false", !s.dismiss("nope"));
  ok("P4: the read mark survives a restart", store().list().find((e) => e.id === secondId)!.read === true);
  let changes = 0;
  s.onChange(() => changes++);
  s.dismiss(secondId);
  ok("P5: dismissing an already-read alert changes nothing", changes === 0);
  s.dismiss(s.list()[0]!.id);
  ok("P6: a real dismiss fires onChange once", changes === 1);
  s.add({ text: "x", peer }, "k9");
  ok("P7: an add fires onChange once", changes === 2);
}

{
  const path = join(dir, "bounded.jsonl");
  const s = store(path);
  let added = 0;
  while (added < ALERTS_KEEP + 5) {
    for (let i = 0; i < CALLER_LIMIT && added < ALERTS_KEEP + 5; i++) {
      if (s.add({ text: `t${added}`, peer }, "bulk").ok) added++;
    }
    clock += LIMIT_WINDOW_MS + 1;
  }
  const items = s.list();
  ok("B1: only the last 500 are kept", added === ALERTS_KEEP + 5 && items.length === ALERTS_KEEP, `added=${added} kept=${items.length}`);
  ok("B2: the oldest were the ones dropped", items[0]!.text === "t5" && items[items.length - 1]!.text === `t${ALERTS_KEEP + 4}`);
  ok("B3: the file is bounded the same way after a restart", store(path).list().length === ALERTS_KEEP);
}

{
  const path = join(dir, "limits.jsonl");
  const s = store(path);
  let accepted = 0;
  for (let i = 0; i < CALLER_LIMIT + 5; i++) if (s.add({ text: "spam", peer }, "noisy").ok) accepted++;
  ok("R1: one caller is limited to its share in the window", accepted === CALLER_LIMIT, `accepted=${accepted}`);
  const r = s.add({ text: "spam", peer }, "noisy");
  ok("R2: past the limit the answer is rate", !r.ok);
  ok("R3: another caller is not affected", s.add({ text: "hello", peer }, "quiet").ok);
  clock += LIMIT_WINDOW_MS + 1;
  ok("R4: the window slides: the noisy caller may send again", s.add({ text: "again", peer }, "noisy").ok);
  clock += LIMIT_WINDOW_MS + 1;
  let global = 0;
  for (let i = 0; i < GLOBAL_LIMIT + 10; i++) if (s.add({ text: "g", peer }, `caller${i}`).ok) global++;
  ok("R5: many callers together are held to the global ceiling", global === GLOBAL_LIMIT, `accepted=${global}`);
}

{
  const path = join(dir, "damaged.jsonl");
  writeFileSync(path, `${JSON.stringify({ id: "good", at: "t", text: "kept", peer, read: false })}\nnot json\n`);
  const s = store(path);
  ok("D1: a damaged line is skipped, the rest is kept", s.list().length === 1 && s.list()[0]!.id === "good");
  const fresh = new AlertStore(join(dir, "never", "made.jsonl"), () => clock);
  ok("D2: a missing file is an empty store, and its directory is created", fresh.list().length === 0 && existsSync(join(dir, "never")));
}

{
  const worst = Array.from({ length: ALERTS_KEEP }, (_, i) => ({ id: `${i}`.padStart(10, "0"), at: "2026-11-05T12:00:00.000Z", text: "\u0001".repeat(ALERT_TEXT_MAX), peer: { id: "abcd1234", status: "verified" as const }, read: false }));
  const frame = JSON.stringify({ type: "alerts", items: worst, deviceCodes: [] });
  ok("F1: the largest possible alerts frame stays well under broker-web's 16 MiB frame limit", frame.length < 0.8 * 16 * 1024 * 1024, `${frame.length} bytes`);
}

ok("L1: the peer wire label drops claims, pid and starttime", JSON.stringify(alertPeer({ id: "abcd1234", status: "mismatch", herdrPane: "w1:p1", claims: "forged00", pid: 7, starttime: 9, bootId: "b" })) === '{"id":"abcd1234","status":"mismatch","herdrPane":"w1:p1"}');
ok("L2: the rate-limit key is the root's id, never a claim", callerKey({ id: "abcd1234", status: "mismatch", claims: "forged00" }) === "abcd1234" && callerKey({ status: "unverified" }) === "unverified");

{
  let tick = Date.parse("2026-11-05T12:00:00.000Z");
  const dc = new DeviceCodes(() => tick, 40);
  let changes = 0;
  dc.onChange(() => changes++);
  dc.add("dc1", "ops", { verificationUrl: "https://device.sso.us-east-1.amazonaws.com/", userCode: "WXYZ-ABCD" });
  const [one] = dc.list();
  ok("C1: a device code is listed with its session, code, url and expiry", dc.list().length === 1 && one!.userCode === "WXYZ-ABCD" && one!.session === "ops" && Date.parse(one!.expiresAt) - Date.parse(one!.at) === 40);
  ok("C2: adding fires onChange", changes === 1);
  dc.remove("dc1");
  ok("C3: removing drops it and fires onChange", dc.list().length === 0 && changes === 2);
  dc.remove("dc1");
  ok("C4: removing twice is quiet", changes === 2);
  dc.add("dc2", "ops", { verificationUrl: "https://device.sso.us-east-1.amazonaws.com/", userCode: "AAAA-BBBB" });
  await new Promise((r) => setTimeout(r, 120));
  ok("C5: an unfinished login's code expires by itself, with a change event", dc.list().length === 0 && changes === 4);
  ok("C6: the default lifetime matches AWS's ten minutes", DEVICE_CODE_TTL_MS === 600_000);
}

rmSync(dir, { recursive: true, force: true });
const EXPECTED = 33;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
