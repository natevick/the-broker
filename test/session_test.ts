import { spawn } from "node:child_process";
import { createServer as createHttpServer } from "node:http";
import { createConnection, createServer, type Socket } from "node:net";
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { GrantStore } from "../src/grants.ts";
import {
  SessionTracker,
  confirmProcess,
  isClaudeProcess,
  loadExpectedUids,
  parseStat,
  parseUptimeTicks,
  processAlive,
  readBootId,
  readPeerCred,
  readProc,
  readUptimeTicks,
  sanitizeHerdrPane,
  sessionDisplayId,
  sessionIdFromArgv,
  sessionPinAlive,
  sessionRoot,
  shortSessionId,
  type ProcSnap,
  type ProcReader,
} from "../src/session.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

function snap(pid: number, comm: string, ppid: number, starttime: number, argv0 = comm, argv?: readonly string[]): ProcSnap {
  return { pid, comm, argv0, ...(argv ? { argv } : {}), ppid, starttime };
}

function tree(rows: ProcSnap[]): ProcReader {
  const byPid = new Map(rows.map((row) => [row.pid, row]));
  return (pid) => byPid.get(pid);
}

const claude = snap(8, "claude", 1, 50, "/home/agent/.local/bin/claude");
const version = snap(7, "2.1.296", 8, 60, "/home/agent/.local/share/claude/versions/2.1.296", [
  "/home/agent/.local/share/claude/versions/2.1.296",
  "--print",
  "--session-id",
  "abcd1234-dead-beef",
  "--resume=https://api.anthropic.com/v1/code/sessions/abcd1234-dead-beef",
]);
const shell = snap(6, "zsh", 7, 70, "zsh");
const curl = snap(5, "curl", 6, 80, "curl");
const chain = tree([claude, version, shell, curl]);

ok("the versioned binary is a session root", isClaudeProcess(version) && isClaudeProcess(claude));
ok("a semver comm is a session root when argv0 was rewritten", isClaudeProcess({ comm: "2.1.296", argv0: "node" }));
ok("an exe path under claude/versions/<semver> is a session root", isClaudeProcess({ comm: "node", argv0: "node", exe: "/home/agent/.local/share/claude/versions/2.1.296" }));
ok("an argument that mentions claude is not the CLI", !isClaudeProcess(snap(1, "zsh", 1, 1, "zsh")) && !isClaudeProcess({ comm: "zsh", argv0: "/usr/bin/zsh" }));
ok("argv0 basename claude counts when comm was rewritten", isClaudeProcess({ comm: "node", argv0: "/home/agent/.local/bin/claude" }));
ok("a path component named claude is not enough", !isClaudeProcess({ comm: "node", argv0: "/home/agent/.local/share/claude/local/node" }));
ok("a versions directory that is not a semver is not a session root", !isClaudeProcess({ comm: "node", argv0: "/home/agent/.local/share/claude/versions/latest" }));
ok("a partial version is not a semver comm", !isClaudeProcess({ comm: "2.1", argv0: "/tmp/2.1" }));

const root = sessionRoot(5, chain);
ok("the walk stops at the versioned child, not the remote-control parent", root?.pid === 7 && root.starttime === 60, JSON.stringify(root));
ok("the remote-control parent is its own session", sessionRoot(8, chain)?.pid === 8);

const remote = snap(100, "claude", 1, 10, "/home/agent/.local/bin/claude");
const childA = snap(101, "2.1.296", 100, 11, "/home/agent/.local/share/claude/versions/2.1.296");
const childB = snap(102, "2.1.296", 100, 12, "/home/agent/.local/share/claude/versions/2.1.296");
const toolA = snap(201, "curl", 101, 21, "curl");
const toolB = snap(202, "curl", 102, 22, "curl");
const remoteTree = tree([remote, childA, childB, toolA, toolB]);
const idA = sessionRoot(201, remoteTree);
const idB = sessionRoot(202, remoteTree);
const boot = readBootId();
const idBoot = (id: { pid: number; starttime: number } | undefined) => (id && boot ? { ...id, bootId: boot } : undefined);
ok(
  "one remote-control parent with two versioned children is two sessions",
  idA?.pid === 101 && idA.starttime === 11 && idB?.pid === 102 && idB.starttime === 12 && sessionRoot(100, remoteTree)?.pid === 100,
  JSON.stringify({ idA, idB }),
);
const grantDir = mkdtempSync(join(tmpdir(), "sess-rc-"));
const rcGrants = new GrantStore(join(grantDir, "grants.json"), {
  onEvent() {},
  awsAllowed: () => true,
  fileAction: () => "ask" as const,
  sessionAlive: (pid, start) => (pid === 101 && start === 11) || (pid === 102 && start === 12),
});
const rcMade = rcGrants.apply("create", {}, {
  action: "git status",
  argv: ["git", "status"],
  creds: [],
  session: { status: "verified", identity: idBoot(idA), shortId: "01P665mi" },
});
const rcGrant = rcMade.ok ? rcMade.grant : undefined;
ok(
  "a grant from one versioned child does not match the other",
  !!boot && !!rcGrant && rcGrant.session !== "*" && rcGrant.session?.pid === 101 && rcGrant.session?.bootId === boot &&
    rcGrants.find(["git", "status"], { creds: [] }, false, { status: "verified", identity: idBoot(idA) })?.id === rcGrant.id &&
    !rcGrants.find(["git", "status"], { creds: [] }, false, { status: "verified", identity: idBoot(idB) }),
  JSON.stringify(rcMade),
);
rmSync(grantDir, { recursive: true, force: true });
ok("a process with no claude ancestor is not a session", sessionRoot(5, tree([curl, snap(6, "zsh", 1, 70)])) === undefined);
ok("a cycle does not walk forever", sessionRoot(3, tree([snap(3, "curl", 4, 3), snap(4, "zsh", 3, 4)])) === undefined);
ok("pid 1 is not a session", sessionRoot(1, tree([snap(1, "claude", 0, 1)])) === undefined);

const deep: ProcSnap[] = [];
for (let pid = 2; pid <= 34; pid++) deep.push(snap(pid, "sh", pid - 1, pid, "sh"));
deep[0] = snap(2, "claude", 1, 2, "claude");
ok("a claude at depth 32 is the session", sessionRoot(33, tree(deep))?.pid === 2);
ok("a claude past the depth cap is not", sessionRoot(34, tree(deep)) === undefined);

const spaced = "12 (claude (agent)) S 9 " + Array.from({ length: 17 }, () => "0").join(" ") + " 4242 0";
const parsed = parseStat(spaced);
ok("stat comm may contain spaces and parentheses, and starttime is field 22", parsed?.pid === 12 && parsed.comm === "claude (agent)" && parsed.ppid === 9 && parsed.starttime === 4242, JSON.stringify(parsed));
ok("a truncated stat is not a process", parseStat("12 (claude) S 1") === undefined);

const procRoot = mkdtempSync(join(tmpdir(), "sess-proc-"));
const procPid = join(procRoot, "42");
mkdirSync(procPid);
const statBody = `42 (claude) S 7 ${Array.from({ length: 17 }, () => "1").join(" ")} 99 0\n`;
writeFileSync(join(procPid, "stat"), statBody);
writeFileSync(join(procPid, "cmdline"), Buffer.from("/home/agent/.local/bin/claude\0--resume\0"));
const fromDisk = readProc(42, procRoot);
ok("readProc uses stat and cmdline argv0", fromDisk?.pid === 42 && fromDisk.comm === "claude" && fromDisk.ppid === 7 && fromDisk.starttime === 99 && fromDisk.argv0 === "/home/agent/.local/bin/claude" && fromDisk.argv?.[1] === "--resume", JSON.stringify(fromDisk));
ok("a missing pid does not throw", readProc(99, procRoot) === undefined && readProc(0) === undefined);
rmSync(procRoot, { recursive: true, force: true });

const self = readProc(process.pid);
const selfAgain = readProc(process.pid);
ok("live /proc/self parses and the starttime is stable", !!self && self.pid === process.pid && self.comm.length > 0 && self.starttime === selfAgain?.starttime, JSON.stringify(self));

let reads = 0;
const flipping: ProcReader = (pid) => {
  reads++;
  return snap(pid, "curl", 1, reads === 1 ? 10 : 11);
};
ok("a pid whose starttime changes between reads is not confirmed", confirmProcess(4, flipping) === undefined);
ok("a stable starttime is the same process", confirmProcess(4, () => snap(4, "curl", 1, 10))?.starttime === 10);
ok("processAlive requires the same starttime", processAlive(4, 10, () => snap(4, "curl", 1, 10)) && !processAlive(4, 11, () => snap(4, "curl", 1, 10)) && !processAlive(4, 10, () => undefined));

const caller = 1000;
function tracker(alive: Map<number, ProcSnap>, cred: { pid: number; uid: number } | undefined, uids: number[] = [caller]) {
  return new SessionTracker({
    expectedUids: uids,
    readProc: (pid) => alive.get(pid),
    peerCred: async () => cred ? { pid: cred.pid, uid: cred.uid, gid: 1000 } : undefined,
  });
}

const live = new Map<number, ProcSnap>([[5, curl], [6, shell], [7, version], [8, claude]]);
let cred: { pid: number; uid: number } | undefined = { pid: 5, uid: caller };
const sessions = new SessionTracker({
  expectedUids: [caller],
  readProc: (pid) => live.get(pid),
  peerCred: async () => cred ? { pid: cred.pid, uid: cred.uid, gid: 1000 } : undefined,
});
const first = await sessions.observe(undefined, { session: "abcd1234-dead-beef", herdrPane: "w1:p1" });
ok("a claim that matches the root cmdline is that session", first.match.status === "verified" && first.match.identity?.pid === 7 && first.match.identity.starttime === 60 && first.match.identity.bootId === boot && first.label.bootId === boot && first.label.id === "abcd1234" && first.label.claims === undefined && first.label.herdrPane === "w1:p1" && first.label.pid === 7 && sessions.idMismatches === 0, JSON.stringify(first));
const again = await sessions.observe(undefined, { session: "abcd1234-dead-beef" });
ok("the same root stays verified", again.match.status === "verified" && again.label.id === "abcd1234" && sessions.idMismatches === 0);

const otherClaude = snap(18, "claude", 1, 90, "claude", ["claude", "--resume", "e284de28-22a2-48b7-9646-41894bf077e5"]);
const otherCurl = snap(15, "curl", 18, 91, "curl");
live.set(18, otherClaude);
live.set(15, otherCurl);
cred = { pid: 15, uid: caller };
const mismatch = await sessions.observe(undefined, { session: "abcd1234-dead-beef", herdrPane: "w9:p2" });
ok(
  "a process that claims another id is labeled as itself",
  mismatch.match.status === "mismatch" && mismatch.match.identity?.pid === 18 && mismatch.label.id === "e284de28" && mismatch.label.claims === "abcd1234" && mismatch.label.id !== "abcd1234" && sessions.idMismatches === 1,
  JSON.stringify(mismatch),
);
const counted = await sessions.observe(undefined, { session: "abcd1234-dead-beef" });
ok("each mismatched claim is counted", counted.match.status === "mismatch" && counted.label.id === "e284de28" && counted.label.claims === "abcd1234" && sessions.idMismatches === 2);
cred = { pid: 5, uid: caller };
const ownerAfter = await sessions.observe(undefined, { session: "abcd1234-dead-beef" });
ok("the owner stays verified after the other process claimed its id", ownerAfter.match.status === "verified" && ownerAfter.label.id === "abcd1234" && ownerAfter.label.claims === undefined && ownerAfter.match.identity?.pid === 7 && sessions.idMismatches === 2, JSON.stringify(ownerAfter));

live.delete(7);
cred = { pid: 15, uid: caller };
const rebound = await sessions.observe(undefined, { session: "abcd1234-dead-beef" });
ok("a dead session does not hand its label to the next claimer", rebound.match.status === "mismatch" && rebound.label.id === "e284de28" && rebound.label.claims === "abcd1234" && rebound.match.identity?.pid === 18 && sessions.idMismatches === 3, JSON.stringify(rebound));

const noAncestor = tracker(new Map([[5, snap(5, "curl", 1, 5)]]), { pid: 5, uid: caller });
const unverified = await noAncestor.observe(undefined, { session: "abcd1234-dead-beef" });
ok("no session root is unverified and the claim is not the label", unverified.match.status === "unverified" && !unverified.match.identity && unverified.label.id === undefined && unverified.label.claims === undefined && noAncestor.idMismatches === 0, JSON.stringify(unverified));

// A bare `claude` or a named resume has no session id of its own, so a claim
// can't contradict it: verified, labeled by pid or name, the claim shown only.
const bareRoot = tracker(new Map([[5, { ...curl, ppid: 40 }], [40, snap(40, "claude", 1, 30, "claude", ["claude"])]]), { pid: 5, uid: caller });
const bare = await bareRoot.observe(undefined, { session: "8025e2f9-4ac9-49fe-a795-0ace7db14144" });
ok("a bare claude root with a claim is verified, not a mismatch", bare.match.status === "verified" && bare.label.id === "pid 40" && bare.label.claims === "8025e2f9" && bareRoot.idMismatches === 0, JSON.stringify(bare));
const namedRoot = tracker(new Map([[5, { ...curl, ppid: 41 }], [41, snap(41, "claude", 1, 30, "claude", ["claude", "--resume", "classic-modernization"])]]), { pid: 5, uid: caller });
const named = await namedRoot.observe(undefined, { session: "11111111-2222-4333-8444-555555555555" });
ok("a named resume with a claim is verified, not a mismatch", named.match.status === "verified" && named.label.claims === "11111111" && namedRoot.idMismatches === 0, JSON.stringify(named));

const wrongUid = tracker(live, { pid: 15, uid: 9 });
const foreign = await wrongUid.observe(undefined, { session: "abcd1234-other" });
ok("a uid that is not an expected caller is unverified", foreign.match.status === "unverified" && wrongUid.idMismatches === 0);

const noCred = tracker(live, undefined);
ok("a peercred failure is unverified, not a throw", (await noCred.observe(undefined, { session: "abcd1234-dead-beef" })).match.status === "unverified");

cred = { pid: 15, uid: caller };
const junk = await sessions.observe(undefined, { session: "not a session\nid", herdrPane: "-rf" });
ok("a claimed id or pane that is not a label is dropped", junk.label.id === "e284de28" && junk.label.claims === undefined && junk.label.herdrPane === undefined && junk.match.status === "verified" && junk.match.identity?.pid === 18, JSON.stringify(junk.label));
const rexBlock = "block:0123abcd-4567-89ab-cdef-0123456789ab";
ok(
  "a rex block, session and window id is a usable pane label, and a leading dash or a 65th character is not",
  sanitizeHerdrPane(rexBlock) === rexBlock &&
    sanitizeHerdrPane(rexBlock.replace("block", "session")) === rexBlock.replace("block", "session") &&
    sanitizeHerdrPane(rexBlock.replace("block", "window")) === rexBlock.replace("block", "window") &&
    sanitizeHerdrPane("-" + rexBlock) === undefined &&
    sanitizeHerdrPane("b".repeat(65)) === undefined,
);
ok(
  "--session-id wins over a resume URL, and a resume URL alone is not an id",
  sessionIdFromArgv(["bin", "--resume=https://api.anthropic.com/v1/code/sessions/cse_01P665miuGHfSMxhJiTvwQDg", "--session-id", "cse_01P665miuGHfSMxhJiTvwQDg"]) === "cse_01P665miuGHfSMxhJiTvwQDg" &&
    sessionIdFromArgv(["bin", "--resume=https://api.anthropic.com/v1/code/sessions/cse_01P665miuGHfSMxhJiTvwQDg"]) === undefined &&
    sessionIdFromArgv(["claude", "--resume", "53e0c4dc-f72c-4b77-8237-248c91096c1f"]) === "53e0c4dc-f72c-4b77-8237-248c91096c1f" &&
    sessionDisplayId(undefined, 18) === "pid 18" &&
    sessionDisplayId("cse_01P665miuGHfSMxhJiTvwQDg", 18) === "01P665mi",
);
ok("the short id is the first 8 characters", shortSessionId("abcd1234-dead-beef") === "abcd1234" && shortSessionId(undefined) === undefined);
ok(
  "a cse_ prefix is stripped so short labels differ",
  shortSessionId("cse_01P665miuGHfSMxhJiTvwQDg") === "01P665mi" &&
    shortSessionId("cse_01F5q762gjvN39ivVEoUDNVW") === "01F5q762" &&
    shortSessionId("cse_") === undefined,
);

const lone = snap(4, "claude", 1, 40, "claude", ["claude", "--resume", "abcd1234-dead-beef"]);
function bootTracker(bootId: () => string | undefined) {
  return new SessionTracker({
    expectedUids: [caller],
    readProc: (pid) => (pid === 4 ? lone : undefined),
    peerCred: async () => ({ pid: 4, uid: caller, gid: 1000 }),
    bootId,
  });
}
const missingBoot = bootTracker(() => undefined);
const missing = await missingBoot.observe(undefined, { session: "abcd1234-dead-beef" });
ok("a missing boot id is unverified", missing.match.status === "unverified" && !missing.match.identity && missing.label.id === undefined && missingBoot.idMismatches === 0, JSON.stringify(missing));
const malformedBoot = bootTracker(() => "not-a-boot");
ok("a malformed boot id is unverified", (await malformedBoot.observe(undefined, { session: "abcd1234-dead-beef" })).match.status === "unverified");
const thrownBoot = bootTracker(() => { throw new Error("unreadable"); });
ok("an unreadable boot id is unverified", (await thrownBoot.observe(undefined, { session: "abcd1234-dead-beef" })).match.status === "unverified");
const fixed = "11111111-1111-4111-8111-111111111111";
const stamped = await bootTracker(() => fixed.toUpperCase()).observe(undefined, {});
ok("observe stores the boot id lowercase", stamped.match.status === "verified" && stamped.match.identity?.bootId === fixed && stamped.label.bootId === fixed, JSON.stringify(stamped.match.identity));
ok(
  "a pin matches only this boot while the process is alive",
  !!boot &&
    sessionPinAlive({ pid: 4, starttime: 40, bootId: boot }, () => true) &&
    sessionPinAlive({ pid: 4, starttime: 40, bootId: boot.toUpperCase() }, () => true) &&
    !sessionPinAlive({ pid: 4, starttime: 40, bootId: "00000000-0000-4000-8000-000000000000" }, () => true) &&
    !sessionPinAlive({ pid: 4, starttime: 40 }, () => true) &&
    !sessionPinAlive({ pid: 4, starttime: 40, bootId: boot }, () => false) &&
    !sessionPinAlive({ pid: 4, starttime: 40, bootId: boot }, () => { throw new Error("dead"); }),
);
ok(
  "uptime ticks are centiseconds, floored",
  parseUptimeTicks("2865125.81 100.00\n") === 286512581 &&
    parseUptimeTicks("10") === 1000 &&
    parseUptimeTicks("0.5 1\n") === 50 &&
    parseUptimeTicks("1.999") === 199 &&
    parseUptimeTicks("nope") === undefined &&
    parseUptimeTicks("") === undefined,
);
const liveTicks = readUptimeTicks();
ok("live uptime is a tick count", liveTicks !== undefined && liveTicks > 0, String(liveTicks));

const latePeer = snap(31, "curl", 30, 500, "curl");
const lateRoot = snap(30, "claude", 1, 400, "claude", ["claude", "--resume", "abcd1234-dead-beef"]);
function ageTracker(rows: ProcSnap[], peerPid: number) {
  const procs = new Map(rows.map((row) => [row.pid, row]));
  return new SessionTracker({
    expectedUids: [caller],
    readProc: (pid) => procs.get(pid),
    peerCred: async () => ({ pid: peerPid, uid: caller, gid: 1000 }),
    uptimeTicks: () => 1_000_000,
  });
}
const ages = ageTracker([lateRoot, latePeer], 31);
ok(
  "a peer that starts after the request is unverified",
  (await ages.observe(undefined, { session: "abcd1234-dead-beef" }, 450)).match.status === "unverified" && ages.idMismatches === 0,
);
const reusedRoot = snap(30, "claude", 1, 200, "claude", ["claude", "--resume", "abcd1234-dead-beef"]);
const olderChild = snap(31, "curl", 30, 100, "curl");
ok(
  "a root that starts after the request is unverified",
  (await ageTracker([reusedRoot, olderChild], 31).observe(undefined, { session: "abcd1234-dead-beef" }, 150)).match.status === "unverified",
);
const born = snap(32, "claude", 1, 200, "claude", ["claude", "--resume", "abcd1234-dead-beef"]);
const sameAge = ageTracker([born], 32);
const onTime = await sameAge.observe(undefined, { session: "abcd1234-dead-beef" }, 200);
ok("a starttime equal to the arrival ticks is verified", onTime.match.status === "verified" && onTime.match.identity?.pid === 32, JSON.stringify(onTime.match));
ok("one tick later is unverified", (await sameAge.observe(undefined, { session: "abcd1234-dead-beef" }, 199)).match.status === "unverified");
const unread = new SessionTracker({
  expectedUids: [caller],
  readProc: (pid) => (pid === 32 ? born : undefined),
  peerCred: async () => ({ pid: 32, uid: caller, gid: 1000 }),
  uptimeTicks: () => undefined,
});
ok("an unreadable uptime is unverified", (await unread.observe(undefined, { session: "abcd1234-dead-beef" })).match.status === "unverified");
const exploded = new SessionTracker({
  expectedUids: [caller],
  readProc: (pid) => (pid === 32 ? born : undefined),
  peerCred: async () => ({ pid: 32, uid: caller, gid: 1000 }),
  uptimeTicks: () => { throw new Error("unreadable"); },
});
ok("a throwing uptime read is unverified", (await exploded.observe(undefined, { session: "abcd1234-dead-beef" })).match.status === "unverified");
ok("a non-integer arrival count is unverified", (await sameAge.observe(undefined, { session: "abcd1234-dead-beef" }, 200.5)).match.status === "unverified");

const passwd = join(mkdtempSync(join(tmpdir(), "sess-pw-")), "passwd");
writeFileSync(passwd, "root:x:0:0::/root:/bin/bash\nagent:x:1000:1000::/home/agent:/bin/bash\n");
ok("the default caller uid is the agent user", loadExpectedUids({}, passwd).join() === "1000");
ok("BROKER_CALLER_UIDS replaces that list", loadExpectedUids({ BROKER_CALLER_UIDS: "1000,1002" }, passwd).join() === "1000,1002");
ok("a malformed caller list matches nobody", loadExpectedUids({ BROKER_CALLER_UIDS: "1000,nope" }, passwd).length === 0);
ok("an empty caller list matches nobody", loadExpectedUids({ BROKER_CALLER_UIDS: "" }, passwd).length === 0);

const sockDir = mkdtempSync(join(tmpdir(), "sess-sock-"));
const sockPath = join(sockDir, "exec.sock");
const seen: { pid?: number; uid?: number; http?: boolean } = {};
const server = createServer((sock) => {
  void readPeerCred(sock).then((cred) => {
    seen.pid = cred?.pid;
    seen.uid = cred?.uid;
    sock.end("ok");
  });
});
await new Promise<void>((resolve) => server.listen(sockPath, resolve));
const child = spawn("python3", ["-I", "-c", [
  "import os, socket, sys",
  "print(os.getpid(), flush=True)",
  "s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)",
  "s.connect(sys.argv[1])",
  "s.recv(8)",
].join("\n"), sockPath], { stdio: ["ignore", "pipe", "pipe"] });
let childOut = "";
child.stdout.on("data", (chunk: Buffer) => { childOut += chunk.toString("utf8"); });
const childCode = await new Promise<number>((resolve) => child.on("close", (code) => resolve(code ?? 1)));
const childPid = Number(childOut.trim());
ok("SO_PEERCRED returns the connecting process pid", childCode === 0 && seen.pid === childPid && seen.uid === process.getuid(), `child ${childPid} peer ${seen.pid} uid ${seen.uid} exit ${childCode}`);
server.close();

const httpPath = join(sockDir, "http.sock");
const httpServer = createHttpServer(async (req, res) => {
  const chunks: Buffer[] = [];
  for await (const chunk of req) chunks.push(chunk as Buffer);
  const cred = await readPeerCred(req.socket);
  seen.http = true;
  res.end(JSON.stringify({ pid: cred?.pid, body: Buffer.concat(chunks).toString("utf8") }));
});
await new Promise<void>((resolve) => httpServer.listen(httpPath, resolve));
const httpChild = spawn("python3", ["-I", "-c", [
  "import os, socket, sys",
  "s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)",
  "s.connect(sys.argv[1])",
  "body = b'{}'",
  "req = b'POST /exec HTTP/1.1\\r\\nHost: localhost\\r\\nContent-Length: 2\\r\\nConnection: close\\r\\n\\r\\n' + body",
  "s.sendall(req)",
  "data = b''",
  "while True:",
  "    chunk = s.recv(4096)",
  "    if not chunk: break",
  "    data += chunk",
  "print(os.getpid())",
  "print(data.decode())",
].join("\n"), httpPath], { stdio: ["ignore", "pipe", "pipe"] });
let httpOut = "";
let httpErr = "";
httpChild.stdout.on("data", (chunk: Buffer) => { httpOut += chunk.toString("utf8"); });
httpChild.stderr.on("data", (chunk: Buffer) => { httpErr += chunk.toString("utf8"); });
const httpCode = await new Promise<number>((resolve) => httpChild.on("close", (code) => resolve(code ?? 1)));
const httpPid = Number(httpOut.split("\n")[0]);
const httpBody = httpOut.split("\n").slice(1).join("\n");
ok(
  "peercred on an HTTP unix socket still returns the client and the response is readable",
  httpCode === 0 && seen.http === true && httpBody.includes(`"pid":${httpPid}`) && httpBody.includes('"body":"{}"'),
  `exit ${httpCode} err ${httpErr} out ${httpOut}`,
);
httpServer.close();
rmSync(sockDir, { recursive: true, force: true });

const deadDir = mkdtempSync(join(tmpdir(), "sess-dead-"));
const deadPath = join(deadDir, "s.sock");
let deadSock: Socket | undefined;
const deadServer = createServer((sock) => {
  deadSock = sock;
  sock.destroy();
});
await new Promise<void>((resolve) => deadServer.listen(deadPath, resolve));
await new Promise<void>((resolve, reject) => {
  const client = createConnection(deadPath);
  client.on("close", () => resolve());
  client.on("error", reject);
});
const deadCred = await readPeerCred(deadSock);
deadServer.close();
rmSync(deadDir, { recursive: true, force: true });
ok("a destroyed socket is unverified", deadCred === undefined);

const EXPECTED = 62;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
