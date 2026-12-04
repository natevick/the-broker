import { mkdtempSync, readFileSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { GrantStore, execSocketRefusal, GRANT_WRITE_REFUSED, type Grant, type GrantRequestSession } from "../src/grants.ts";
import { readBootId } from "../src/session.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const dir = mkdtempSync(join(tmpdir(), "grant-sess-"));
const file = join(dir, "grants.json");
let clock = 1_000_000;
const alive = new Set<string>();
const key = (pid: number, start: number) => `${pid}:${start}`;
const hooks = {
  onEvent() {},
  awsAllowed: () => true,
  fileAction: () => "ask" as const,
  sessionAlive: (pid: number, start: number) => alive.has(key(pid, start)),
};
const store = new GrantStore(file, hooks, () => clock);
store.load();

const BOOT = readBootId() ?? "";
const OTHER_BOOT = "00000000-0000-4000-8000-000000000000";
const ctx = { creds: [] as string[] };
const pin = (pid: number, starttime: number, status: GrantRequestSession["status"] = "verified", shortId?: string): GrantRequestSession =>
  ({ status, identity: { pid, starttime, bootId: BOOT }, shortId });
const req = (pid: number, starttime: number, status: GrantRequestSession["status"] = "verified") =>
  ({ status, identity: { pid, starttime, bootId: BOOT } });

alive.add(key(8, 50));
alive.add(key(18, 90));

const fromCmd = (argv: readonly string[], session: GrantRequestSession) => ({ action: argv.join(" "), argv, creds: [] as string[], session });

const created = store.apply("create", {}, fromCmd(["git", "status"], pin(8, 50, "verified", "abcd1234")));
const grant = created.ok ? created.grant : undefined;
ok(
  "create-from-pending defaults to the requesting session",
  !!grant && grant.session !== "*" && grant.session?.pid === 8 && grant.session?.starttime === 50 && grant.session?.bootId === BOOT && grant.session?.label === "abcd1234" && grant.session?.mismatch !== true,
  JSON.stringify(created),
);
const same = store.find(["git", "status"], ctx, false, req(8, 50));
ok(
  "that grant matches only the same live identity",
  same?.id === grant?.id &&
    !store.find(["git", "status"], ctx, false, req(18, 90)) &&
    !store.find(["git", "status"], ctx, false, { status: "unverified" }) &&
    !store.find(["git", "status"], ctx),
);

const explicit = store.apply("create", { scope: "all" }, fromCmd(["git", "diff"], pin(8, 50, "verified", "abcd1234")));
ok("an explicit all-sessions choice is stored as *", explicit.ok && explicit.grant?.session === "*" && !!store.find(["git", "diff"], ctx, false, { status: "unverified" }), JSON.stringify(explicit));

const star = store.apply("create", { scope: "*" }, fromCmd(["git", "log"], pin(8, 50)));
ok("scope * is the same all-sessions grant", star.ok && star.grant?.session === "*");

const unverified = store.apply("create", {}, fromCmd(["git", "fetch"], { status: "unverified", shortId: "abcd1234" }));
ok(
  "an unverified request is not pinned unless all sessions is explicit",
  !unverified.ok && unverified.ok === false && unverified.error === "requesting session is unverified; choose all sessions explicitly",
  JSON.stringify(unverified),
);
const unverifiedAll = store.apply("create", { scope: "all" }, fromCmd(["git", "fetch"], { status: "unverified" }));
ok("all sessions is allowed for an unverified request", unverifiedAll.ok && unverifiedAll.grant?.session === "*");

const direct = store.apply("create", { match: "echo direct" });
ok("a direct create with no session selected is all sessions", direct.ok && direct.grant?.session === "*");
const directRequest = store.apply("create", { match: "echo nope", scope: "request" });
ok("a direct create cannot ask for this session", !directRequest.ok && directRequest.ok === false && directRequest.error === "no session selected", JSON.stringify(directRequest));

const clientPid = store.apply("create", { match: "echo pid", scope: "all", pid: 8, starttime: 50 });
ok("a client pid is refused on the approval socket", !clientPid.ok && clientPid.ok === false && clientPid.error === "session scope cannot be set by the client", JSON.stringify(clientPid));
const clientSession = store.apply("create", { match: "echo sess", session: { pid: 8, starttime: 50 } }, fromCmd(["echo", "sess"], pin(8, 50)));
ok("a client session object is refused", !clientSession.ok && clientSession.ok === false && clientSession.error === "session scope cannot be set by the client");

const mismatchGrant = store.apply("create", {}, fromCmd(["git", "show"], pin(18, 90, "mismatch", "abcd1234")));
ok(
  "a mismatched caller is pinned to its own identity, not the id it claimed",
  mismatchGrant.ok && mismatchGrant.grant?.session !== "*" && mismatchGrant.grant?.session?.pid === 18 && mismatchGrant.grant?.session?.mismatch === true && mismatchGrant.grant?.session?.label === "abcd1234",
  JSON.stringify(mismatchGrant),
);
ok(
  "mismatch does not widen matching, and the caller's own grant still matches",
  store.find(["git", "status"], ctx, false, req(18, 90, "mismatch"))?.id !== grant?.id &&
    store.find(["git", "show"], ctx, false, req(18, 90, "mismatch"))?.id === mismatchGrant.grant?.id &&
    store.find(["git", "status"], ctx, false, req(8, 50, "mismatch"))?.id === grant?.id,
);

const id = grant!.id;
const beforeEdit = store.list().find((g) => g.id === id);
const edited = store.apply("edit", { id, match: "git status --short", scope: "all" });
const afterEdit = store.list().find((g) => g.id === id);
ok(
  "edit cannot change session scope and leaves the grant untouched",
  !edited.ok && edited.ok === false && edited.error === "session scope cannot be changed" && afterEdit?.match === beforeEdit?.match && afterEdit?.session && afterEdit.session !== "*" && afterEdit.session.pid === 8,
  JSON.stringify(edited),
);
const extended = store.apply("extend", { id, duration: "1h", session: { pid: 18, starttime: 90 } });
ok("extend cannot change session scope", !extended.ok && extended.ok === false && extended.error === "session scope cannot be changed" && store.list().find((g) => g.id === id)?.expiresAt === grant!.expiresAt, JSON.stringify(extended));

alive.delete(key(8, 50));
const dead = store.list().find((g) => g.id === id);
ok(
  "a dead session grant stays listed as session ended and does not match",
  !!dead && dead.session !== "*" && dead.session?.ended === true && store.find(["git", "status"], ctx, false, req(8, 50))?.id !== id && store.list().some((g) => g.id === id),
  JSON.stringify(dead?.session),
);
store.prune();
ok("prune does not delete a session grant just because the process is gone", store.list().some((g) => g.id === id));
const saved = JSON.parse(readFileSync(file, "utf-8")) as { grants: Grant[] };
const onDisk = saved.grants.find((g) => g.id === id);
ok("ended is not written to grants.json", !!onDisk && onDisk.session !== "*" && onDisk.session?.ended === undefined && onDisk.session?.bootId === BOOT, JSON.stringify(onDisk?.session));

alive.add(key(8, 50));
const revived = store.list().find((g) => g.id === id);
ok("the same pid and starttime matching again clears session ended", !!revived && revived.session !== "*" && revived.session?.ended === false && !!store.find(["git", "status"], ctx, false, req(8, 50)));

clock = (grant!.expiresAt ?? 0) + 1;
store.prune();
ok("expiry still removes a session grant", !store.list().some((g) => g.id === id));

const noHookFile = join(dir, "nohook.json");
const noHook = new GrantStore(noHookFile, { onEvent() {}, awsAllowed: () => true, fileAction: () => "ask" as const }, () => 1);
const seeded = noHook.apply("create", { match: "echo global" });
ok("a store with no liveness hook still creates an all-sessions grant", seeded.ok && seeded.grant?.session === "*");
writeFileSync(noHookFile, JSON.stringify({
  grants: [
    { id: "pinned", match: "echo pin", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 8, starttime: 50, bootId: BOOT, label: "abcd1234" } },
    { id: "noboot", match: "echo noboot", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 8, starttime: 50, label: "abcd1234" } },
    { id: "legacy", match: "echo old", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "" },
    { id: "badall", match: "echo bad", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: "all" },
    { id: "empty", match: "echo empty", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: {} },
    { id: "pid1", match: "echo pid1", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 1, starttime: 0 } },
    { id: "badboot", match: "echo badboot", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 8, starttime: 50, bootId: "nope" } },
    { id: "kept", match: "echo kept", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: "*" },
  ],
}), { mode: 0o600 });
const restarted = new GrantStore(noHookFile, { onEvent() {}, awsAllowed: () => true, fileAction: () => "ask" as const, sessionAlive: () => true }, () => 1);
restarted.load();
const ids = restarted.list().map((g) => g.id).sort();
ok("a malformed session is dropped and a legacy grant stays global", JSON.stringify(ids) === JSON.stringify(["kept", "legacy", "noboot", "pinned"].sort()), JSON.stringify(ids));
ok(
  "without a live process the reloaded pin does not match; with the hook it does",
  !!restarted.find(["echo", "pin"], ctx, false, req(8, 50)) && !restarted.find(["echo", "pin"], ctx, false, req(8, 51)),
);
const noBootListed = restarted.list().find((g) => g.id === "noboot");
ok(
  "a pin with no boot id is ended and does not match",
  !!noBootListed && noBootListed.session !== "*" && noBootListed.session?.ended === true && !restarted.find(["echo", "noboot"], ctx, false, req(8, 50)),
  JSON.stringify(noBootListed?.session),
);
const deadRestart = new GrantStore(noHookFile, { onEvent() {}, awsAllowed: () => true, fileAction: () => "ask" as const, sessionAlive: () => false }, () => 1);
deadRestart.load();
const listed = deadRestart.list().find((g) => g.id === "pinned");
ok(
  "after restart a dead process is session ended and does not match",
  !!listed && listed.session !== "*" && listed.session?.ended === true && !deadRestart.find(["echo", "pin"], ctx, false, req(8, 50)) && !!deadRestart.find(["echo", "old"], ctx, false, { status: "unverified" }),
  JSON.stringify(listed?.session),
);

const endedFile = join(dir, "ended.json");
writeFileSync(endedFile, JSON.stringify({
  grants: [{ id: "lie", match: "echo lie", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 8, starttime: 50, bootId: BOOT, ended: true, label: "abcd1234" } }],
}), { mode: 0o600 });
const trusted = new GrantStore(endedFile, { onEvent() {}, awsAllowed: () => true, fileAction: () => "ask" as const, sessionAlive: () => true }, () => 1);
trusted.load();
const lie = trusted.list().find((g) => g.id === "lie");
ok("a persisted ended flag is ignored when the process is alive", !!lie && lie.session !== "*" && lie.session?.ended === false && !!trusted.find(["echo", "lie"], ctx, false, req(8, 50)), JSON.stringify(lie?.session));
trusted.apply("edit", { id: "lie", note: "kept" });
const diskLie = JSON.parse(readFileSync(endedFile, "utf-8")) as { grants: Grant[] };
ok("the next save drops the ended flag", diskLie.grants[0]?.note === "kept" && diskLie.grants[0]?.session !== "*" && diskLie.grants[0]?.session?.ended === undefined, JSON.stringify(diskLie.grants[0]?.session));

const noAlive = new GrantStore(join(dir, "closed.json"), { onEvent() {}, awsAllowed: () => true, fileAction: () => "ask" as const }, () => 1);
writeFileSync(join(dir, "closed.json"), JSON.stringify({
  grants: [{ id: "c1", match: "echo closed", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 8, starttime: 50, bootId: BOOT } }],
}), { mode: 0o600 });
noAlive.load();
const closed = noAlive.list().find((g) => g.id === "c1");
ok("a missing liveness hook fails closed for a session grant", !!closed && closed.session !== "*" && closed.session?.ended === true && !noAlive.find(["echo", "closed"], ctx, false, req(8, 50)));

ok("grant.create with a scope is still refused on exec.sock", execSocketRefusal({ type: "grant.create", scope: "all", match: "id" }) === GRANT_WRITE_REFUSED);
ok("a command may carry a session label and a scope field", execSocketRefusal({ command: "id", session: "abcd1234", herdrPane: "w1:p1", scope: "all" }) === null);

const indef = new GrantStore(join(dir, "indef.json"), hooks, () => clock);
const stayed = indef.apply("create", { match: "echo stay", duration: "indefinite" }, fromCmd(["echo", "stay"], pin(9, 1, "verified", "pid 9")));
const stayedGrant = stayed.ok ? stayed.grant : undefined;
const stayedListed = indef.list().find((g) => g.id === stayedGrant?.id);
ok(
  "an indefinite grant whose process is gone stays listed and does not match",
  !!stayedGrant && !!stayedListed && stayedListed.session !== "*" && stayedListed.session?.ended === true &&
    !indef.find(["echo", "stay"], ctx, false, req(9, 1)) && indef.list().some((g) => g.id === stayedGrant.id),
  JSON.stringify(stayedListed?.session),
);
indef.prune();
ok("prune does not delete an ended indefinite grant", indef.list().some((g) => g.id === stayedGrant?.id));

const otherBoot = new GrantStore(join(dir, "other-boot.json"), {
  onEvent() {},
  awsAllowed: () => true,
  fileAction: () => "ask" as const,
  sessionAlive: () => true,
}, () => 1);
writeFileSync(join(dir, "other-boot.json"), JSON.stringify({
  grants: [{ id: "oldboot", match: "echo oldboot", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "", session: { pid: 8, starttime: 50, bootId: OTHER_BOOT, label: "abcd1234" } }],
}), { mode: 0o600 });
otherBoot.load();
const oldBoot = otherBoot.list().find((g) => g.id === "oldboot");
ok(
  "a different boot is ended and does not match even when the pid is alive",
  !!oldBoot && oldBoot.session !== "*" && oldBoot.session?.ended === true &&
    !otherBoot.find(["echo", "oldboot"], ctx, false, { status: "verified", identity: { pid: 8, starttime: 50, bootId: OTHER_BOOT } }) &&
    !otherBoot.find(["echo", "oldboot"], ctx, false, req(8, 50)) &&
    otherBoot.list().some((g) => g.id === "oldboot"),
  JSON.stringify(oldBoot?.session),
);

rmSync(dir, { recursive: true, force: true });
const EXPECTED = 32;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
