import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { QUEUE_MAX_PENDING, QUEUE_TTL_DEFAULT_MS, Queue, type QueueEntry } from "../src/queue.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const dir = mkdtempSync(join(tmpdir(), "queue-"));
const T0 = Date.UTC(2026, 10, 6, 12, 0, 0);
const HOUR = 3_600_000;
let clock = T0;
let seq = 0;
let nextId = 1000;
const expired: QueueEntry[] = [];
const hooks = { ttlMs: 24 * HOUR, onExpired: (e: QueueEntry) => { expired.push(e); } };
const fresh = (file = join(dir, `queue-${++seq}.jsonl`)) => new Queue(file, hooks, () => clock);
const entry = (over: Partial<QueueEntry> = {}): QueueEntry => ({
  id: ++nextId, command: "psql", args: ["-c", "select pg_cancel_backend(1)"], cwd: "/run/empty", fullCommand: "psql -c select pg_cancel_backend(1)",
  queuedAt: new Date(clock).toISOString(), ...over,
});

ok("D0: the default TTL is 24 hours", QUEUE_TTL_DEFAULT_MS === 24 * HOUR);

const d = fresh();
let changes = 0;
d.onChange(() => { changes++; });
const first = d.add(entry());
ok("D1: a first add is stored", first.status === "added" && d.list().length === 1 && changes === 1);
const firstId = first.status === "added" ? first.entry.id : -1;
const again = d.add(entry({ reason: "second reason" }));
ok("D2: the same argv, cwd, profile and creds is not queued twice and returns the existing id", again.status === "duplicate" && again.entry.id === firstId && d.list().length === 1);
ok("D3: a duplicate changes nothing and keeps the first reason", changes === 1 && d.list()[0]!.reason === undefined);

const variants: Array<[string, Partial<QueueEntry>]> = [
  ["another argument", { args: ["-c", "select pg_cancel_backend(2)"] }],
  ["no arguments", { args: undefined }],
  ["another command", { command: "psql2" }],
  ["another cwd", { cwd: "/elsewhere" }],
  ["a profile", { profile: "workco" }],
  ["an AWS profile", { awsProfile: "corp-rw" }],
  ["credentials", { credentials: ["PGPASSWORD"] }],
];
for (const [label, over] of variants) {
  const v = fresh();
  v.add(entry());
  const r = v.add(entry(over));
  ok(`D4: ${label} is a different request and is queued`, r.status === "added" && v.list().length === 2);
}

const credsA = fresh();
credsA.add(entry({ profile: "p", credentials: ["A", "B"] }));
ok("D5: the same credentials in another order are the same request", credsA.add(entry({ profile: "p", credentials: ["B", "A"] })).status === "duplicate");
ok("D6: a subset of the credentials is a different request", credsA.add(entry({ profile: "p", credentials: ["A"] })).status === "added");

const decided = fresh();
const decidedFirst = decided.add(entry());
decided.remove(decidedFirst.status === "added" ? decidedFirst.entry.id : -1);
ok("D7: once the first item is decided the same argv queues again", decided.add(entry()).status === "added");

const writes = fresh();
const w = (id: number) => entry({ id, command: "", args: undefined, cwd: undefined, fullCommand: "write /x", writeFile: { path: "/x", content: "same" } });
writes.add(w(1));
ok("D8: two writes to the same path are not deduplicated", writes.add(w(2)).status === "added" && writes.list().length === 2);

const e = fresh();
const kept = entry({ queuedAt: new Date(T0).toISOString() });
e.add(kept);
let echanges = 0;
e.onChange(() => { echanges++; });
clock = T0 + 24 * HOUR - 1;
ok("E1: an item one millisecond short of the TTL is still listed and not expired", e.list().length === 1 && expired.length === 0);
clock = T0 + 24 * HOUR;
ok("E2: at the TTL get does not return the item, so an approve cannot run it", e.get(kept.id) === undefined);
ok("E3: it is reported once to the expiry hook", expired.length === 1 && expired[0]!.id === kept.id);
ok("E4: listeners are told so the card list refreshes", echanges === 1);
ok("E5: the item has dropped off the list", e.list().length === 0);
ok("E6: a second look does not report it again", e.list().length === 0 && expired.length === 1);
ok("E7: the removal is on disk", readFileSync(join(dir, `queue-${seq}.jsonl`), "utf-8") === "");

clock = T0;
const mixed = fresh();
const old = entry({ queuedAt: new Date(T0 - 25 * HOUR).toISOString() });
const recent = entry({ args: ["other"], queuedAt: new Date(T0 - HOUR).toISOString() });
const before = expired.length;
const raw = [old, recent].map((x) => JSON.stringify(x)).join("\n") + "\n";
writeFileSync(join(dir, `queue-${seq}.jsonl`), raw);
ok("E8: only the old item expires; the recent one stays", mixed.list().map((x) => x.id).join() === String(recent.id) && expired.length === before + 1 && expired[before]!.id === old.id);

const bad = fresh();
const garbled = entry({ queuedAt: "not a date" });
writeFileSync(join(dir, `queue-${seq}.jsonl`), JSON.stringify(garbled) + "\n");
ok("E9: an item whose time cannot be read is expired, not kept forever", bad.list().length === 0 && expired.at(-1)!.id === garbled.id);

const sweep = fresh();
sweep.add(entry());
clock = T0 + 24 * HOUR;
const swept = sweep.prune();
ok("E10: prune alone, with nobody listing, removes and reports it", swept.length === 1 && sweep.list().length === 0);

clock = T0;
const reopened = fresh();
reopened.add(entry({ id: 5000 }));
clock = T0 + 30 * HOUR;
const afterRestart = new Queue(join(dir, `queue-${seq}.jsonl`), hooks, () => clock);
ok("E11: an item that aged out while the broker was down is expired on the next look", afterRestart.list().length === 0);

clock = T0;
const full = fresh();
for (let i = 0; i < QUEUE_MAX_PENDING; i++) full.add(entry({ args: [`q${i}`] }));
ok("C1: the queue holds exactly QUEUE_MAX_PENDING items", full.list().length === QUEUE_MAX_PENDING);
ok("C2: one more distinct item is refused as full", full.add(entry({ args: ["one-too-many"] })).status === "full" && full.list().length === QUEUE_MAX_PENDING);
ok("C3: a duplicate of a pending item is still answered at the cap", full.add(entry({ args: ["q3"] })).status === "duplicate");
ok("C4: a write is refused at the cap too", full.add(w(9)).status === "full");
clock = T0 + 24 * HOUR;
ok("C5: expiry frees the room", full.add(entry({ args: ["fresh"], queuedAt: new Date(clock).toISOString() })).status === "added" && full.list().length === 1);

rmSync(dir, { recursive: true, force: true });
const EXPECTED = 31;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
