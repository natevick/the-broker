import * as net from "node:net";
import { chmodSync, existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { APPROVAL_TYPE_REFUSED, GRANT_WRITE_REFUSED, GrantStore, TOMBSTONE_CAP, execSocketBlock, execSocketRefusal, expiryFor, grantSkippedForAutonomous, isGrantWrite, sameContext, validCredList, type Grant, type GrantOp } from "../src/grants.ts";
import { globMatches, strictArgvMatches } from "../src/policy.ts";
import { PaneApproval } from "../src/paneapproval.ts";
import { checkWritePath, touchesBoundary } from "../src/writeguard.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

const dir = mkdtempSync(join(tmpdir(), "gr-"));
const file = join(dir, "grants.json");
let clock = Date.UTC(2026, 9, 16, 12, 0, 0);
const events: string[] = [];
let livePane: PaneApproval | undefined;
const hooks = {
  awsAllowed: (name: string) => name !== "unlisted",
  awsIdentity: (name: string) => name === "rw" ? { accountId: "111111111111", roleName: "ReadWrite" } : undefined,
  onEvent: (op: GrantOp, g: Grant) => { events.push(`${op}:${g.id}`); livePane?.broadcastGrants(op, g.id); },
  fileAction: () => "ask" as const,
};
const fresh = (path = file) => { const s = new GrantStore(path, hooks, () => clock); s.load(); return s; };
const MIN = 60_000;
const awsId = { awsAccountId: "111111111111", awsRoleName: "ReadWrite" };
const ctx = { profile: "personal", awsProfile: "rw", ...awsId, creds: ["Y", "X"] };
const good = { match: "echo granted *", ...ctx };

let store = fresh();
const created = store.apply("create", good);
const grant = created.ok ? created.grant! : (undefined as never);
ok("D1: create without a duration field defaults to 15 minutes", created.ok && grant.expiresAt === clock + 15 * MIN, JSON.stringify(created));
ok("D2: the default is 15 minutes for an AWS profile too", grant.awsProfile === "rw" && grant.expiresAt === clock + 15 * MIN);
ok("D3: the presets resolve to 1h, 8h and indefinite", expiryFor("1h", clock) === clock + 60 * MIN && expiryFor("8h", clock) === clock + 480 * MIN && expiryFor("indefinite", clock) === null);
const midnight = new Date(clock); midnight.setHours(24, 0, 0, 0);
ok("D4: until-midnight is the next broker-local midnight", expiryFor("until-midnight", clock) === midnight.getTime());
ok("D5: custom milliseconds are accepted with no cap", expiryFor(5000, clock) === clock + 5000 && expiryFor(10 ** 12, clock) === clock + 10 ** 12);
ok("D6: nonsense durations are refused", [0, -5, 1.5, "forever", "toString", NaN, {}].every((d) => expiryFor(d, clock) === undefined));
ok("D7: an indefinite grant is stored with a null expiry", (() => { const r = store.apply("create", { ...good, match: "echo forever *", duration: "indefinite" }); return r.ok && r.grant!.expiresAt === null; })());
const personal = store.apply("create", { match: "echo personal *", profile: "Personal", creds: ["GH_TOKEN"], duration: "indefinite" });
ok("G5: a direct grant stores the canonical 1Password profile and matches it", personal.ok && personal.grant!.profile === "personal" && !!store.find("echo personal x", { profile: "personal", creds: ["GH_TOKEN"] }) && !store.find("echo personal x", { profile: "Personal", creds: ["GH_TOKEN"] }));
const dashed = store.apply("create", { match: "echo dashed *", profile: "My-Profile", creds: ["K"], duration: "indefinite" });
ok("G5: hyphens in a profile name become underscores", dashed.ok && dashed.grant!.profile === "my_profile" && !!store.find("echo dashed x", { profile: "my_profile", creds: ["K"] }));
const credCtx = { profile: "personal", creds: ["GH_TOKEN"] };
ok("U2: an autonomous request skips a credential grant and a watched one does not", !store.find("echo personal x", credCtx, true) && !!store.find("echo personal x", credCtx, false));
const awsAuto = store.apply("create", { match: "echo awsauto *", awsProfile: "rw", duration: "indefinite" });
ok("U2: an autonomous request skips an AWS grant", awsAuto.ok && !store.find("echo awsauto x", { awsProfile: "rw", ...awsId, creds: [] }, true) && !!store.find("echo awsauto x", { awsProfile: "rw", ...awsId, creds: [] }));
const plainAuto = store.apply("create", { match: "echo plainauto *", duration: "indefinite" });
ok("U2: an autonomous request still uses a credential-free grant", plainAuto.ok && !!store.find("echo plainauto x", { creds: [] }, true));
ok("U2: the helper flags cred and aws grants only when autonomous", grantSkippedForAutonomous({ creds: ["A"] }, true) && grantSkippedForAutonomous({ creds: [], awsProfile: "rw" }, true) && !grantSkippedForAutonomous({ creds: [] }, true) && !grantSkippedForAutonomous({ creds: ["A"] }, false));
const spoofed = store.apply("create", { match: "echo spoof *", awsProfile: "rw", awsAccountId: "999", awsRoleName: "Admin", duration: "indefinite" });
const spoofCtx = { awsProfile: "rw", ...awsId, creds: [] as string[] };
ok("U3: a direct AWS grant stores the resolved account and role, not the client's", spoofed.ok && spoofed.grant!.awsAccountId === awsId.awsAccountId && spoofed.grant!.awsRoleName === awsId.awsRoleName && !!store.find("echo spoof x", spoofCtx) && !store.find("echo spoof x", { ...spoofCtx, awsAccountId: "222222222222" }) && !store.find("echo spoof x", { ...spoofCtx, awsRoleName: "Other" }));
const awsOldDir = mkdtempSync(join(tmpdir(), "gr-aws-"));
const awsOldFile = join(awsOldDir, "grants.json");
writeFileSync(awsOldFile, JSON.stringify({ grants: [
  { id: "old", match: "echo old *", creds: [], awsProfile: "rw", expiresAt: null, uses: 0, createdAt: clock, note: "" },
  { id: "kept", match: "echo kept *", creds: [], awsProfile: "rw", ...awsId, expiresAt: null, uses: 0, createdAt: clock, note: "" },
] }), { mode: 0o600 });
const loadedAws = fresh(awsOldFile);
ok("U3: an AWS grant without an account and role is dropped on load", loadedAws.list().map((g) => g.id).join() === "kept" && !loadedAws.find("echo old x", { awsProfile: "rw", creds: [] }) && !!loadedAws.find("echo kept x", spoofCtx));
rmSync(awsOldDir, { recursive: true, force: true });

const submoduleGrant = store.apply("create", { match: "git submodule **", duration: "indefinite" });
ok(
  "a grant pattern the submodule canary matches is refused",
  !submoduleGrant.ok && /git submodule foreach x/.test(submoduleGrant.ok ? "" : submoduleGrant.error),
  JSON.stringify(submoduleGrant),
);
const editedCanary = store.apply("edit", { id: grant.id, match: "git submodule **" });
ok(
  "editing a grant onto a submodule canary is refused and the grant stays",
  !editedCanary.ok && /git submodule foreach x/.test(editedCanary.ok ? "" : editedCanary.error) && store.list().some((g) => g.id === grant.id && g.match === "echo granted *"),
  JSON.stringify(editedCanary),
);

const modeDir = mkdtempSync(join(tmpdir(), "gr-mode-"));
const modeFile = join(modeDir, "grants.json");
writeFileSync(modeFile, JSON.stringify({ grants: [{ id: "wide", match: "echo wide *", creds: [], expiresAt: null, uses: 0, createdAt: clock, note: "" }] }));
chmodSync(modeFile, 0o644);
const wide = new GrantStore(modeFile, hooks, () => clock);
wide.load();
ok("U5: a grants file that is not mode 0600 is refused", wide.list().length === 0 && readFileSync(modeFile, "utf-8").includes("wide"));
chmodSync(modeFile, 0o600);
const tight = new GrantStore(modeFile, hooks, () => clock);
tight.load();
ok("U5: mode 0600 owned by the broker uid is loaded", tight.list().some((g) => g.id === "wide"));
const noteFile = join(modeDir, "note.json");
writeFileSync(noteFile, JSON.stringify({ grants: [{ id: "long", match: "echo long *", creds: [], expiresAt: null, uses: 0, createdAt: clock, note: "n".repeat(201) }] }), { mode: 0o600 });
ok("U5: sound() drops a grant that textError rejects", fresh(noteFile).list().length === 0);
ok("U6: a grant.create body and a grant* key are grant writes; an exec body is not", isGrantWrite({ type: "grant.create", match: "echo evil *" }) && isGrantWrite({ grant: { create: { match: "echo evil *" } } }) && isGrantWrite({ grantCreate: "x", command: "echo" }) && !isGrantWrite({ command: "echo", args: ["hi"] }) && !isGrantWrite(null));
ok("U6: exec.sock refuses grant writes with the approval-socket error", execSocketBlock({ type: "grant.create" }) === "grant" && execSocketBlock({ type: "grant." }) === "grant" && execSocketBlock({ grant: { create: { match: "echo" } } }) === "grant" && execSocketRefusal({ type: "grant.create", command: "true" }) === GRANT_WRITE_REFUSED);
ok("U6: exec.sock refuses mode.* and activity.* even with a command", execSocketBlock({ type: "mode.set", command: "true" }) === "approval" && execSocketBlock({ type: "mode.subscribe" }) === "approval" && execSocketBlock({ type: "activity.subscribe" }) === "approval" && execSocketBlock({ type: "activity.tail", command: "true" }) === "approval" && execSocketRefusal({ type: "mode.set", command: "true" }) === APPROVAL_TYPE_REFUSED);
ok("U6: a plain exec and a type without the dot are not an exec-socket block", execSocketBlock({ command: "echo", args: ["hi"] }) === null && execSocketBlock({ type: "mode" }) === null && execSocketBlock({ type: "activity" }) === null && execSocketBlock(null) === null && execSocketRefusal({ command: "true" }) === null);
rmSync(modeDir, { recursive: true, force: true });

const mode = statSync(file).mode & 0o777;
ok("M1: grants.json is mode 0600", mode === 0o600, mode.toString(8));
ok("M2: the atomic write leaves no temp file behind", readdirSync(dir).join() === "grants.json", readdirSync(dir).join());

const fresh2 = (ctxOverride: Partial<typeof ctx> & { awsProfile?: string | undefined }) => store.find("echo granted hi", { ...ctx, ...ctxOverride });
ok("T8: a grant matches in its exact creation context, creds in any order", !!fresh2({}) && !!fresh2({ creds: ["X", "Y", "X"] }));
ok("T8: a grant doesn't match under a different 1P profile", !fresh2({ profile: "oss" }));
ok("T8: a grant doesn't match under a different AWS profile", !fresh2({ awsProfile: "ro" }) && !fresh2({ awsProfile: undefined }));
ok("T8: a grant doesn't match under a different creds set (subset, superset, none)", !fresh2({ creds: ["X"] }) && !fresh2({ creds: ["X", "Y", "Z"] }) && !fresh2({ creds: [] }));
ok("T8: a grant doesn't match a different command", !store.find("echo other hi", ctx));
ok("L1: [\"A\\nB\"] is not the same cred set as [\"A\",\"B\"]", !sameContext({ creds: ["A\nB"] }, { creds: ["A", "B"] }) && sameContext({ creds: ["B", "A", "A"] }, { creds: ["A", "B"] }));
ok("L1: a cred name that is not an identifier is rejected", !validCredList(["A\nB"]) && !validCredList(["1bad"]) && !validCredList(["HAS-DASH"]) && validCredList(["GH_TOKEN"]) && !store.apply("create", { match: "echo cred *", profile: "p", creds: ["A\nB"] }).ok);

for (const bad of ["bash *", "*", "sudo *", "curl *", "rm -rf *"]) {
  const r = store.apply("create", { match: bad });
  ok(`T4: create refuses the canary-opening pattern '${bad}'`, !r.ok && /canar/.test(r.error), JSON.stringify(r));
}
const edited = store.apply("edit", { id: grant.id, match: "*" });
ok("T4: edit refuses a canary-opening pattern and leaves the grant unchanged", !edited.ok && store.list().find((g) => g.id === grant.id)!.match === "echo granted *", JSON.stringify(edited));
const edited2 = store.apply("edit", { id: grant.id, match: "echo edited *", note: "n", profile: "evil", creds: [] });
ok("T4: a clean edit changes match and note only, never the context", edited2.ok && edited2.grant!.match === "echo edited *" && edited2.grant!.note === "n" && edited2.grant!.profile === "personal" && edited2.grant!.creds.length === 2, JSON.stringify(edited2));
const mid = store.apply("create", { match: "echo ** hi", duration: "indefinite" });
ok("** is rejected unless it is the last token", !mid.ok && /final token/.test(mid.ok ? "" : mid.error), JSON.stringify(mid));
const midEdit = store.apply("edit", { id: grant.id, match: "echo ** hi" });
ok("edit rejects a mid-pattern ** and leaves the grant", !midEdit.ok && store.list().find((g) => g.id === grant.id)!.match === "echo edited *", JSON.stringify(midEdit));

ok("C1: root is refused on create", !store.apply("create", { ...good, root: true }).ok && !store.apply("create", { ...good, sudo: true }).ok);
ok("C2: wildcard creds, a profile without creds, and an unlisted AWS profile are refused", [
  { ...good, creds: ["X*"] }, { match: "echo a *", profile: "p" }, { ...good, awsProfile: "unlisted" },
].every((m) => !store.apply("create", m).ok));

const extended = store.apply("extend", { id: grant.id, duration: "1h" });
ok("C3: extend needs an explicit duration and counts from now", !store.apply("extend", { id: grant.id }).ok && extended.ok && extended.grant!.expiresAt === clock + 60 * MIN);

store.use(store.list().find((g) => g.id === grant.id)!, 1);
ok("C4: use counts", store.list().find((g) => g.id === grant.id)!.uses === 1);

const persisted = JSON.parse(readFileSync(file, "utf-8")).grants as Grant[];
const reloaded = fresh();
ok("T6: grants survive a broker restart (reload from file)", reloaded.list().length === persisted.length && !!reloaded.find("echo edited hi", ctx), `${persisted.length} on disk`);
ok("T6: uses and expiry survive the restart", reloaded.list().find((g) => g.id === grant.id)!.uses === 1 && reloaded.list().find((g) => g.id === grant.id)!.expiresAt === clock + 60 * MIN);

clock += 61 * MIN;
ok("T5: an expired grant stops matching", !store.find("echo edited hi", ctx) && store.list().every((g) => g.id !== grant.id));
ok("T5: an expired grant is pruned from the file and audited as expired", !readFileSync(file, "utf-8").includes(grant.id) && events.includes(`expire:${grant.id}`));
ok("T5: expired grants are pruned on load", (() => { const s = fresh(); return s.list().every((g) => g.expiresAt === null); })());

const revokee = store.list()[0]!;
ok("C5: revoke removes the grant", store.apply("revoke", { id: revokee.id }).ok && !store.list().some((g) => g.id === revokee.id));
ok("C6: every operation was audited", ["create", "edit", "extend", "use", "expire", "revoke"].every((op) => events.some((e) => e.startsWith(op + ":"))), events.join(" "));

writeFileSync(join(dir, "mixed.json"), JSON.stringify({ grants: [{ ...grant, id: "aa", expiresAt: null, match: "bash *" }, { ...grant, id: "bb", expiresAt: null }] }), { mode: 0o600 });
ok("C7: a hand-edited canary grant is dropped on load", fresh(join(dir, "mixed.json")).list().map((g) => g.id).join() === "bb");
writeFileSync(join(dir, "midstar.json"), JSON.stringify({ grants: [
  { id: "mid", match: "echo ** hi", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "" },
  { id: "okm", match: "echo ok *", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "" },
]}), { mode: 0o600 });
ok("sound() drops a grant whose ** is not last", fresh(join(dir, "midstar.json")).list().map((g) => g.id).join() === "okm");
writeFileSync(join(dir, "newline-cred.json"), JSON.stringify({ grants: [
  { id: "nl", match: "echo nl *", creds: ["A\nB"], profile: "p", expiresAt: null, uses: 0, createdAt: 1, note: "" },
  { id: "okc", match: "echo ok *", creds: ["GH_TOKEN"], profile: "p", expiresAt: null, uses: 0, createdAt: 1, note: "" },
]}), { mode: 0o600 });
ok("L1: sound() drops a grant whose cred name is not an identifier", fresh(join(dir, "newline-cred.json")).list().map((g) => g.id).join() === "okc");
writeFileSync(join(dir, "bad.json"), "{nope", { mode: 0o600 });
ok("C8: a corrupt file is quarantined and the store starts empty", fresh(join(dir, "bad.json")).list().length === 0 && existsSync(join(dir, "bad.json.corrupt")));
const unwritable = new GrantStore(join(dir, "missing", "g.json"), hooks, () => clock);
ok("C9: a failed write refuses the create and changes nothing", !unwritable.apply("create", good).ok && unwritable.list().length === 0);

const lockedDir = mkdtempSync(join(tmpdir(), "gr-lock-"));
const lockedFile = join(lockedDir, "grants.json");
const locked = new GrantStore(lockedFile, hooks, () => clock);
locked.load();
const lockA = locked.apply("create", { match: "echo locka *", duration: "indefinite" });
const lockB = locked.apply("create", { match: "echo lockb *", duration: "indefinite" });
const idA = lockA.ok ? lockA.grant!.id : "";
const idB = lockB.ok ? lockB.grant!.id : "";
chmodSync(lockedDir, 0o500);
const revokedA = locked.revoke(idA);
const revokedB = locked.apply("revoke", { id: idB });
const stillOnDisk = JSON.parse(readFileSync(lockedFile, "utf-8")) as { grants: { id: string }[] };
ok("M1: revoke with an unwritable dir leaves find() empty", !!revokedA && !locked.find("echo locka hi", { creds: [] }) && !locked.find("echo lockb hi", { creds: [] }));
ok("M1: a failed save is not reported as not-found", !!revokedA && revokedA.persisted === false && revokedB.ok === false && revokedB.error === "revoked in memory; NOT persisted");
ok("M1: a second revoke of the same id is not-found, and disk still has both", !locked.revoke(idA) && locked.apply("revoke", { id: idB }).error === "no such grant" && stillOnDisk.grants.map((g) => g.id).sort().join() === [idA, idB].sort().join());
ok("M1: the revoke is audited even when the write failed", events.includes(`revoke:${idA}`) && events.includes(`revoke:${idB}`));
chmodSync(lockedDir, 0o700);
locked.prune();
const rewritten = JSON.parse(readFileSync(lockedFile, "utf-8")) as { grants: { id: string }[]; revoked: string[] };
ok("M1: the next prune retries the write and records tombstones", rewritten.grants.length === 0 && rewritten.revoked.includes(idA) && rewritten.revoked.includes(idB));
rewritten.grants.push({ id: idA, match: "echo locka *", creds: [], expiresAt: null, note: "", createdAt: 1, uses: 0 } as never);
writeFileSync(lockedFile, JSON.stringify(rewritten), { mode: 0o600 });
const resurrected = fresh(lockedFile);
ok("M1: a tombstoned id cannot come back from disk", !resurrected.find("echo locka hi", { creds: [] }) && resurrected.list().every((g) => g.id !== idA));
rmSync(lockedDir, { recursive: true, force: true });

const expDir = mkdtempSync(join(tmpdir(), "gr-exp-"));
const expFile = join(expDir, "grants.json");
const expStore = new GrantStore(expFile, hooks, () => clock);
expStore.load();
const expiring = expStore.apply("create", { match: "echo exp *", duration: 1000 });
const expId = expiring.ok ? expiring.grant!.id : "";
chmodSync(expDir, 0o500);
clock += 1000;
ok("U1: a failed expiry save still drops the grant from memory", expiring.ok && !expStore.find("echo exp hi", { creds: [] }));
const expDisk = JSON.parse(readFileSync(expFile, "utf-8")) as { grants: { id: string }[] };
ok("U1: the expired grant is still on disk after the failed save", expDisk.grants.some((g) => g.id === expId));
chmodSync(expDir, 0o700);
expStore.prune();
const expRewritten = JSON.parse(readFileSync(expFile, "utf-8")) as { grants: { id: string }[] };
ok("U1: the next prune retries the expiry write", expRewritten.grants.every((g) => g.id !== expId));
rmSync(expDir, { recursive: true, force: true });

const useDir = mkdtempSync(join(tmpdir(), "gr-use-"));
const useFile = join(useDir, "grants.json");
const useStore = new GrantStore(useFile, hooks, () => clock);
useStore.load();
const used = useStore.apply("create", { match: "echo use *", duration: "indefinite" });
const useId = used.ok ? used.grant!.id : "";
chmodSync(useDir, 0o500);
useStore.use(used.ok ? used.grant! : "missing", 42);
ok("L3: a failed use save still increments memory and emits the use event", used.ok && useStore.list().find((g) => g.id === useId)!.uses === 1 && events.includes(`use:${useId}`));
chmodSync(useDir, 0o700);
useStore.prune();
const useDisk = JSON.parse(readFileSync(useFile, "utf-8")) as { grants: { id: string; uses: number }[] };
ok("L3: the next prune persists the use count", useDisk.grants.find((g) => g.id === useId)?.uses === 1);
rmSync(useDir, { recursive: true, force: true });

ok("W1: grants.json is a boundary file anywhere, like policy.yaml", touchesBoundary("/elsewhere/grants.json", "/broker") && touchesBoundary("/broker/grants.json", "/broker"));
ok("W2: the write guard refuses grants.json even with an allow root", !checkWritePath("/srv/work/grants.json", "/broker", ["/srv/work"]).ok);

const sock = join(dir, "a.sock");
const pane = new PaneApproval(sock, store);
pane.start();
livePane = pane;
for (let i = 0; i < 100 && !(existsSync(sock) && (statSync(sock).mode & 0o777) === 0o600); i++) await sleep(20);
ok("P0: the approval socket is mode 0600", (statSync(sock).mode & 0o777) === 0o600);

async function client() {
  const s = net.connect(sock);
  const lines: any[] = [];
  let buf = "";
  s.setEncoding("utf-8");
  s.on("data", (c: string) => {
    buf += c;
    for (let i = buf.indexOf("\n"); i >= 0; i = buf.indexOf("\n")) { lines.push(JSON.parse(buf.slice(0, i))); buf = buf.slice(i + 1); }
  });
  await new Promise((r) => s.once("connect", r));
  const waitFor = async (pred: (l: any) => boolean) => { for (let t = 0; t < 1500; t += 10) { const hit = lines.find(pred); if (hit) return hit; await sleep(10); } return undefined; };
  let ref = 0;
  const rpc = async (o: object) => { const r = ++ref; s.write(JSON.stringify({ ...o, ref: r }) + "\n"); return waitFor((l) => l.type === "grant.result" && l.ref === r); };
  return { lines, rpc, waitFor, send: (o: object) => s.write(JSON.stringify(o) + "\n"), close: () => s.destroy() };
}
const settled = async (p: Promise<unknown>) => {
  const result = await Promise.race([p, sleep(80).then(() => "pending" as const)]);
  if (result && typeof result === "object" && "decision" in result) return result.decision;
  return result;
};

const tui = await client();
const legacy = await client();
const sub = await tui.rpc({ type: "grant.subscribe" });
ok("P1: grant.subscribe replies with the current grants", sub.ok && Array.isArray(sub.grants));
const made = await tui.rpc({ type: "grant.create", match: "echo pane *", duration: 1234, note: "from pane" });
ok("P2: grant.create over the approval socket returns the grant", made.ok && made.grant.expiresAt === clock + 1234 && made.grant.note === "from pane", JSON.stringify(made));
ok("P3: a subscribed client is told about the change", !!(await tui.waitFor((l) => l.type === "grants" && l.op === "create" && l.id === made.grant.id)));
ok("P4: a client that never subscribed receives no grant traffic", !legacy.lines.some((l) => String(l.type).startsWith("grant")), JSON.stringify(legacy.lines));
ok("P5: edit, extend, list and revoke work over the socket", (await tui.rpc({ type: "grant.edit", id: made.grant.id, note: "x" })).ok
  && (await tui.rpc({ type: "grant.extend", id: made.grant.id, duration: "indefinite" })).grant.expiresAt === null
  && (await tui.rpc({ type: "grant.list" })).grants.some((g: Grant) => g.id === made.grant.id)
  && (await tui.rpc({ type: "grant.revoke", id: made.grant.id })).ok);
ok("P6: an unknown grant operation is refused", !(await tui.rpc({ type: "grant.explode" })).ok);
let qmarkThrew = false;
let qmark = false;
try { qmark = globMatches("?", "?"); } catch { qmarkThrew = true; }
ok("L4: match '?' does not throw and matches only itself", !qmarkThrew && qmark && !globMatches("x", "?"));
ok("L4: '?' in a URL is literal", globMatches("https://x/?q=1", "https://x/?q=1") && !globMatches("https://x/q=1", "https://x/?q=1"));
ok("L4: '1?3' does not match '3'", !globMatches("3", "1?3") && !globMatches("gh pr merge 3", "gh pr merge 1?3") && globMatches("gh pr merge 1?3", "gh pr merge 1?3"));
ok("L4: inside a * token, ? is literal", strictArgvMatches(["https://x/?q=1"], "https://x/?q=*") && !strictArgvMatches(["https://x/q=1"], "https://x/?q=*") && !strictArgvMatches(["https://x/Xq=1"], "https://x/?q=*"));
const qCreated = await tui.rpc({ type: "grant.create", match: "?" });
ok("L4: creating a '?' grant over the socket replies instead of killing the broker", qCreated?.ok === true && qCreated.grant.match === "?", JSON.stringify(qCreated));

const grantable = pane.requestApproval({ requestId: 7, action: "echo granted hi", credentials: ["K"], profile: "p", grantable: true }, 60_000);
const root = pane.requestApproval({ requestId: 8, action: 'ROOT ["/usr/bin/id"]', root: true }, 60_000);
const refused = await tui.rpc({ type: "grant.create", match: "ROOT *", requestId: 8 });
ok("T3: root can't be granted: creating from a root request is refused and the request stays pending", !refused.ok && (await settled(root)) === "pending", JSON.stringify(refused));
const mismatch = await tui.rpc({ type: "grant.create", match: "echo nope *", requestId: 7 });
ok("P7: a pattern that doesn't cover the pending request is refused", !mismatch.ok && (await settled(grantable)) === "pending", JSON.stringify(mismatch));
const approving = await tui.rpc({ type: "grant.create", match: "echo granted *", requestId: 7, profile: "evil", creds: ["EVIL"], awsProfile: "unlisted" });
ok("P8: creating from a pending request approves it", approving.ok && (await settled(grantable)) === "approved", JSON.stringify(approving));
ok("P9: the grant takes its context from the pending request, never the client", approving.grant.profile === "p" && approving.grant.creds.join() === "K" && approving.grant.awsProfile === undefined);
ok("L3: creating from a pending request counts that run", approving.grant.uses === 1);
ok("P10: the executed request can learn which grant approved it", pane.takeGrantId(7) === approving.grant.id && pane.takeGrantId(7) === undefined);
const late = await tui.rpc({ type: "grant.create", match: "echo granted *", requestId: 7 });
ok("P11: creating from an already-settled request is refused", !late.ok, JSON.stringify(late));
legacy.send({ id: 8, decision: "deny" });
ok("P12: the existing decision protocol is unchanged", (await settled(root)) === "denied");
const awsPending = pane.requestApproval({ requestId: 11, action: "echo aws hi", aws: { profile: "rw", accountId: "333333333333", roleName: "Seen" }, grantable: true }, 60_000);
const awsGrant = await tui.rpc({ type: "grant.create", match: "echo aws *", requestId: 11, awsProfile: "other", awsAccountId: "999", awsRoleName: "Admin" });
ok("U3: a grant from a pending request keeps the account and role the human saw", awsGrant.ok && awsGrant.grant.awsProfile === "rw" && awsGrant.grant.awsAccountId === "333333333333" && awsGrant.grant.awsRoleName === "Seen" && (await settled(awsPending)) === "approved", JSON.stringify(awsGrant));
const pendingFrom = (argv: readonly string[], match?: string) =>
  store.apply("create", match === undefined ? {} : { match }, { action: argv.join(" "), argv, creds: [] });
const refusedPending: [string, readonly string[]][] = [
  ["bare star", ["git", "push", "origin", "*"]],
  ["double star", ["gh", "pr", "merge", "**"]],
  ["branch glob", ["git", "push", "origin", "agent/*"]],
  ["star path", ["*", "/srv/agent/repo/evil.sh"]],
  ["format star", ["git", "-C", "/srv/agent/repo", "log", "--format=*"]],
  ["rm star", ["rm", "/srv/agent/repo/*"]],
  ["space in a token", ["git", "commit", "-m", "fix bug"]],
  ["empty token", ["git", "status", ""]],
];
for (const [label, argv] of refusedPending) {
  const refused = pendingFrom(argv);
  ok(`pending ${label} is not stored as a pattern`, !refused.ok && refused.error === "pending argv is not a pattern (a token contains `*`, `\"`, whitespace, or is empty). Type the pattern explicitly.", JSON.stringify(refused));
}
const prefilled = pendingFrom(["git", "push", "origin", "*"], "git push origin *");
ok("a match pre-filled with the joined argv is the same refusal when a token contains *", !prefilled.ok && prefilled.error.includes("Type the pattern explicitly"), JSON.stringify(prefilled));
for (const spaced of ["git push origin  *", "git push origin * ", " git push origin *", "git\tpush origin *"]) {
  const r = pendingFrom(["git", "push", "origin", "*"], spaced);
  ok(`a pre-fill differing only in whitespace is refused: ${JSON.stringify(spaced)}`, !r.ok && r.error.includes("Type the pattern explicitly"), JSON.stringify(r));
}
const cleanArgv = ["git", "commit", "-m", "fix"];
const clean = pendingFrom(cleanArgv);
ok(
  "a clean pending argv becomes an exact grant",
  clean.ok && clean.grant!.match === "git commit -m fix" && !!store.find(cleanArgv, { creds: [] }) && !store.find(["git", "commit", "-m", "fix2"], { creds: [] }) && !store.find(["git", "commit", "-m", "fix", "extra"], { creds: [] }) && !store.find(["git", "commit", "-m", "fi"], { creds: [] }),
  JSON.stringify(clean),
);
const explicit = pendingFrom(["git", "push", "origin", "agent/foo"], "git push origin agent/*");
ok(
  "an explicit pattern that is not the joined argv is stored and matches only what it says",
  explicit.ok && explicit.grant!.match === "git push origin agent/*" && !!store.find(["git", "push", "origin", "agent/foo"], { creds: [] }) && !!store.find(["git", "push", "origin", "agent/bar"], { creds: [] }) && !store.find(["git", "push", "origin", "main"], { creds: [] }),
  JSON.stringify(explicit),
);

const qPending = pane.requestApproval({ requestId: 12, action: "gh pr view 1?3", argv: ["gh", "pr", "view", "1?3"], grantable: true }, 60_000);
const qExact = await tui.rpc({ type: "grant.create", requestId: 12 });
ok("a grant from a pending request stores the exact argv with nothing escaped", qExact.ok && qExact.grant.match === "gh pr view 1?3" && !String(qExact.grant.match).includes("\\"), JSON.stringify(qExact));
ok("that literal ? matches only the same token", !!store.find(["gh", "pr", "view", "1?3"], { creds: [] }) && !store.find(["gh", "pr", "view", "13"], { creds: [] }) && !store.find(["gh", "pr", "view", "3"], { creds: [] }) && (await settled(qPending)) === "approved");

tui.close();
legacy.close();
rmSync(dir, { recursive: true, force: true });

const bare = (id: string) => ({ id, match: "echo cap", creds: [], expiresAt: null, uses: 0, createdAt: 1, note: "" });
const capDir = mkdtempSync(join(tmpdir(), "gr-cap-"));
const capFile = join(capDir, "grants.json");
const capStore = fresh(capFile);
const capIds: string[] = [];
for (let i = 0; i < TOMBSTONE_CAP + 2; i++) {
  const createdCap = capStore.apply("create", { match: "echo cap", duration: "indefinite" });
  if (createdCap.ok) capIds.push(createdCap.grant!.id);
}
for (const id of capIds) capStore.revoke(id);
const capDisk = JSON.parse(readFileSync(capFile, "utf-8")) as { grants: { id: string }[]; revoked: string[] };
const oldestCap = capIds[0] ?? "";
const newestCap = capIds[capIds.length - 1] ?? "";
ok(
  "cap: extra revokes keep the newest tombstones and drop the oldest",
  capIds.length === TOMBSTONE_CAP + 2 && capDisk.grants.length === 0 && capDisk.revoked.length === TOMBSTONE_CAP && capDisk.revoked.includes(newestCap) && !capDisk.revoked.includes(oldestCap),
);
const newestBack = join(capDir, "newest.json");
writeFileSync(newestBack, JSON.stringify({ grants: [bare(newestCap)], revoked: capDisk.revoked }), { mode: 0o600 });
ok("cap: an id still inside the cap cannot be written back", fresh(newestBack).list().every((g) => g.id !== newestCap));
const oldestBack = join(capDir, "oldest.json");
writeFileSync(oldestBack, JSON.stringify({ grants: [bare(oldestCap)], revoked: capDisk.revoked }), { mode: 0o600 });
ok("cap: an id trimmed past the cap can be written back", fresh(oldestBack).list().some((g) => g.id === oldestCap));

const residentIds = Array.from({ length: TOMBSTONE_CAP + 1 }, (_, i) => `b${i.toString(16).padStart(7, "0")}`);
const residentOldest = residentIds[0]!;
const residentDropped = residentIds[1]!;
const residentNewest = residentIds[residentIds.length - 1]!;
const residentFile = join(capDir, "resident.json");
writeFileSync(residentFile, JSON.stringify({ grants: [bare(residentOldest), bare("live0001")], revoked: residentIds }), { mode: 0o600 });
const residentStore = fresh(residentFile);
const residentDisk = JSON.parse(readFileSync(residentFile, "utf-8")) as { grants: { id: string }[]; revoked: string[] };
ok(
  "cap: a tombstone whose grant is still on disk is kept and the grant is dropped",
  residentStore.list().every((g) => g.id !== residentOldest) && residentStore.list().some((g) => g.id === "live0001") && residentDisk.revoked.includes(residentOldest) && residentDisk.revoked.includes(residentNewest) && !residentDisk.revoked.includes(residentDropped) && !residentDisk.grants.some((g) => g.id === residentOldest) && residentDisk.revoked.length === TOMBSTONE_CAP,
);

const failDir = mkdtempSync(join(tmpdir(), "gr-cap-fail-"));
const failFile = join(failDir, "grants.json");
const failStore = fresh(failFile);
const failIds: string[] = [];
for (let i = 0; i < TOMBSTONE_CAP + 1; i++) {
  const createdFail = failStore.apply("create", { match: "echo cap", duration: "indefinite" });
  if (createdFail.ok) failIds.push(createdFail.grant!.id);
}
chmodSync(failDir, 0o500);
for (const id of failIds) failStore.revoke(id);
chmodSync(failDir, 0o700);
failStore.prune();
const failDisk = JSON.parse(readFileSync(failFile, "utf-8")) as { grants: { id: string }[]; revoked: string[] };
ok(
  "cap: a revoke that has not been persisted is kept past the cap",
  failIds.length === TOMBSTONE_CAP + 1 && failDisk.grants.length === 0 && failDisk.revoked.length === TOMBSTONE_CAP + 1 && failDisk.revoked.includes(failIds[0]!) && failDisk.revoked.includes(failIds[failIds.length - 1]!),
);
rmSync(capDir, { recursive: true, force: true });
rmSync(failDir, { recursive: true, force: true });
const EXPECTED = 114;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
