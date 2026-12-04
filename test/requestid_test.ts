import { RequestIds } from "../src/requestid.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const firstRun = new RequestIds(1_792_000_000_000);
const a = [firstRun.next(), firstRun.next(), firstRun.next()];
ok("ids within one run are strictly increasing", a[0] < a[1] && a[1] < a[2]);
ok("issued counts only this run's ids", firstRun.issued === 3);

const secondRun = new RequestIds(1_792_000_060_000);
ok("a restarted broker never reuses an earlier id", secondRun.next() > a[2], `next ${secondRun.next()}`);

const live = new RequestIds();
const id = live.next();
ok("the default seed is the current time in ms", Math.abs(id - Date.now()) < 5_000);
ok("an id is a safe integer", Number.isSafeInteger(id));
ok("an id survives a JSON round trip exactly", JSON.parse(JSON.stringify({ requestId: id })).requestId === id);
ok("an id fits a signed 64-bit Go int", BigInt(id) < 2n ** 63n);
ok("parseInt of an id is exact", parseInt(String(id), 10) === id);

let threw = false;
try { new RequestIds(Number.MAX_SAFE_INTEGER).next(); } catch { threw = true; }
ok("running out of safe integers is an error, not a silent repeat", threw);
let badSeed = false;
try { new RequestIds(-1); } catch { badSeed = true; }
ok("a bad seed is refused", badSeed);

console.log(`\n${n} assertions executed, ${failed} failed`);
process.exit(failed ? 1 : 0);
