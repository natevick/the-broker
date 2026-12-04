// Kernel identity of the Claude session that opened an exec.sock connection.
//
// agent sessions share one unix user, so a claimed CLAUDE_CODE_SESSION_ID, an
// env var, or a key file is not an identity. The connecting pid comes from
// SO_PEERCRED. The session is the nearest ancestor that is a Claude session
// root: comm or argv0 basename `claude`, or the versioned binary under
// `…/claude/versions/<semver>` (its comm is often that semver). Nearest wins,
// so each remote-control child is its own session. A session-scoped grant
// matches that pid, field 22 of its stat (start time), and this boot's
// `/proc/sys/kernel/random/boot_id`. The peer and the root must already have
// been running at the tick count taken from `/proc/uptime` when the request
// arrived. A process that starts later is not that request.
//
// comm and cmdline are chosen by the process. A same-uid descendant of a
// session's claude process therefore is that session: it can name itself
// something else, but it cannot pick a different parent. A process that is
// not under that claude, or whose uid is not an expected caller, is not that
// session even if it copies the claimed id.
import { AsyncLocalStorage } from "node:async_hooks";
import { spawn } from "node:child_process";
import * as fs from "node:fs";
import type { Socket } from "node:net";

export const SESSION_WALK_MAX = 32;

/** Audit and approval label for the request that is in flight. */
export const requestAudit = new AsyncLocalStorage<SessionAudit>();

export interface PeerCred {
  pid: number;
  uid: number;
  gid: number;
}

export interface ProcSnap {
  pid: number;
  comm: string;
  /** argv[0] from /proc/<pid>/cmdline. Empty when cmdline cannot be read. */
  argv0: string;
  /** Full cmdline. Empty when cmdline cannot be read. */
  argv?: readonly string[];
  /**
   * /proc/<pid>/exe when the kernel allows the read. Empty across uids.
   * A trailing " (deleted)" is stripped.
   */
  exe?: string;
  ppid: number;
  starttime: number;
}

export type ProcReader = (pid: number) => ProcSnap | undefined;

export interface SessionIdentity {
  pid: number;
  starttime: number;
  /** `/proc/sys/kernel/random/boot_id` when this identity was taken. */
  bootId?: string;
}

export type SessionStatus = "verified" | "unverified" | "mismatch";

/** What grant matching sees. Mismatch still carries the caller's own identity. */
export interface SessionMatch {
  status: SessionStatus;
  identity?: SessionIdentity;
}

/**
 * Approval-socket label. `pid` and `starttime` stay on the in-memory request
 * so a grant can be pinned to it. They are stripped before the frame is sent.
 */
export interface SessionLabel {
  /** Root's own short id, or `pid <n>` when the root has none. Never the claim. */
  id?: string;
  status: SessionStatus;
  herdrPane?: string;
  /** Short claimed id, set only when it differs from the root's own id. */
  claims?: string;
  pid?: number;
  starttime?: number;
  /** Boot id of the identity. Stripped before the approval frame is sent. */
  bootId?: string;
}

export interface SessionAudit {
  id?: string;
  status: SessionStatus;
  herdrPane?: string;
  claims?: string;
}

export interface ResolvedSession {
  match: SessionMatch;
  label: SessionLabel;
  audit: SessionAudit;
}

const ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;
/** boot_id is a uuid. Compared case-insensitively, stored lowercase. */
export const BOOT_ID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
/** A real Claude session id: a UUID, or a remote-control `cse_` id. Resume names are not. */
const SESSION_UUID_RE = /^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|cse_[A-Za-z0-9]{8,})$/;
const PANE_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$/;

/** Claimed CLAUDE_CODE_SESSION_ID. Compared with the root's own id. Not a label by itself. */
export function sanitizeSessionId(value: unknown): string | undefined {
  if (typeof value !== "string" || value.length === 0 || value.length > 128) return undefined;
  return ID_RE.test(value) ? value : undefined;
}

/**
 * First eight characters, after a leading `cse_`. Remote-control ids share
 * that prefix, so the tail is what distinguishes them. An id that is only
 * the prefix has no label.
 */
export function shortSessionId(id: string | undefined): string | undefined {
  if (!id) return undefined;
  const bare = id.startsWith("cse_") ? id.slice(4) : id;
  if (!bare) return undefined;
  return bare.slice(0, 8);
}

/**
 * The session id the root process was started with. `--session-id` wins.
 * `--resume` counts only when its value is itself an id. A resume URL is not.
 */
export function sessionIdFromArgv(argv: readonly string[] | undefined): string | undefined {
  if (!argv) return undefined;
  const take = (flag: string): string | undefined => {
    for (let i = 0; i < argv.length; i++) {
      const arg = argv[i] ?? "";
      if (arg === flag) {
        const id = sanitizeSessionId(argv[i + 1]);
        if (id) return id;
      } else if (arg.startsWith(`${flag}=`)) {
        const id = sanitizeSessionId(arg.slice(flag.length + 1));
        if (id) return id;
      }
    }
    return undefined;
  };
  return take("--session-id") ?? take("--resume");
}

/** Short id of the root, or `pid <n>` when the root's cmdline has no session id. */
export function sessionDisplayId(ownId: string | undefined, rootPid: number): string {
  return shortSessionId(ownId) ?? `pid ${rootPid}`;
}

export function sanitizeHerdrPane(value: unknown): string | undefined {
  if (typeof value !== "string" || value.length === 0 || value.length > 64) return undefined;
  return PANE_RE.test(value) ? value : undefined;
}

/**
 * Semver as the kernel shows it. comm is at most 15 bytes, so a longer
 * version string only matches when it still fits. USER_HZ is not involved.
 */
const SEMVER_SRC = String.raw`(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`;
const SEMVER_RE = new RegExp(`^${SEMVER_SRC}$`);
/** `…/claude/versions/<semver>` or a path underneath that directory. */
const VERSIONED_CLAUDE_RE = new RegExp(String.raw`(?:^|/)claude/versions/(?:${SEMVER_SRC})(?:/|$)`);

/**
 * A session root is the Claude Code CLI or the versioned binary it execs.
 *
 * The CLI shows up as comm `claude` (argv0 `claude` or `.../bin/claude`).
 * Remote control keeps that parent and execs `…/claude/versions/<semver>`
 * once per session (comm is often the semver, argv0 is that path). Nearest
 * wins, so those children are not the parent. A path component named
 * `claude`, or a later argument that mentions it, is not a root. A process
 * that sets its own comm to a semver becomes its own root and does not join
 * its parent.
 */
export function isClaudeProcess(snap: { comm: string; argv0: string; exe?: string }): boolean {
  if (snap.comm === "claude" || SEMVER_RE.test(snap.comm)) return true;
  const base = snap.argv0.split("/").pop() ?? "";
  if (base === "claude") return true;
  if (VERSIONED_CLAUDE_RE.test(snap.argv0)) return true;
  return !!snap.exe && VERSIONED_CLAUDE_RE.test(snap.exe);
}

/**
 * `/proc/<pid>/stat` field 2 is the comm in parentheses (it may contain
 * spaces and parentheses). Field 22, starttime, is the 20th field after the
 * closing parenthesis.
 */
export function parseStat(stat: string): { pid: number; comm: string; ppid: number; starttime: number } | undefined {
  const open = stat.indexOf("(");
  const close = stat.lastIndexOf(")");
  if (open < 1 || close < open) return undefined;
  const pid = Number(stat.slice(0, open).trim());
  const comm = stat.slice(open + 1, close);
  const rest = stat.slice(close + 1).trim().split(/\s+/);
  if (rest.length < 20) return undefined;
  const ppid = Number(rest[1]);
  const starttime = Number(rest[19]);
  if (!Number.isSafeInteger(pid) || pid <= 0) return undefined;
  if (!Number.isSafeInteger(ppid) || ppid < 0) return undefined;
  if (!Number.isSafeInteger(starttime) || starttime < 0) return undefined;
  return { pid, comm, ppid, starttime };
}

/** `/proc/stat` starttime is in ticks of this size. It is not the kernel's HZ. */
export const USER_HZ = 100;

/**
 * First field of `/proc/uptime` (seconds) as ticks. Extra fractional digits
 * are dropped, so the count is never rounded up. Unparseable text is undefined.
 */
export function parseUptimeTicks(text: string): number | undefined {
  const match = /^\s*(\d+)(?:\.(\d+))?/.exec(text);
  if (!match || match[1] === undefined) return undefined;
  const whole = Number(match[1]);
  const centi = Number((match[2] ?? "").padEnd(2, "0").slice(0, 2));
  if (!Number.isSafeInteger(whole) || !Number.isSafeInteger(centi)) return undefined;
  const ticks = whole * USER_HZ + centi;
  if (!Number.isSafeInteger(ticks) || ticks < 0) return undefined;
  return ticks;
}

/** Ticks since boot. A missing or malformed file is unverified. */
export function readUptimeTicks(procRoot = "/proc"): number | undefined {
  try {
    return parseUptimeTicks(fs.readFileSync(`${procRoot}/uptime`, "utf8"));
  } catch {
    return undefined;
  }
}

/** This boot. A missing or malformed file is unverified, not "whatever pid is there". */
export function readBootId(procRoot = "/proc"): string | undefined {
  try {
    const text = fs.readFileSync(`${procRoot}/sys/kernel/random/boot_id`, "utf8").trim().toLowerCase();
    return BOOT_ID_RE.test(text) ? text : undefined;
  } catch {
    return undefined;
  }
}

/**
 * A stored pin is that process only on the boot that created it. A missing
 * boot id does not match. `alive` is the pid+starttime check; a throw is dead.
 */
export function sessionPinAlive(
  pin: { pid: number; starttime: number; bootId?: string },
  alive: (pid: number, starttime: number) => boolean,
  bootId: string | undefined = readBootId(),
): boolean {
  try {
    if (!bootId || !pin.bootId) return false;
    const current = bootId.toLowerCase();
    const pinned = pin.bootId.toLowerCase();
    if (!BOOT_ID_RE.test(current) || !BOOT_ID_RE.test(pinned) || pinned !== current) return false;
    return alive(pin.pid, pin.starttime) === true;
  } catch {
    return false;
  }
}

export function readProc(pid: number, root = "/proc"): ProcSnap | undefined {
  if (!Number.isSafeInteger(pid) || pid <= 0) return undefined;
  const dir = `${root}/${pid}`;
  let text: string;
  try {
    text = fs.readFileSync(`${dir}/stat`, "utf8");
  } catch {
    return undefined;
  }
  const parsed = parseStat(text);
  if (!parsed || parsed.pid !== pid) return undefined;
  let argv: string[] = [];
  try {
    argv = cmdlineArgv(fs.readFileSync(`${dir}/cmdline`));
  } catch {
    argv = [];
  }
  const argv0 = argv[0] ?? "";
  let exe = "";
  try {
    exe = fs.readlinkSync(`${dir}/exe`);
    if (exe.endsWith(" (deleted)")) exe = exe.slice(0, -" (deleted)".length);
  } catch {
    exe = "";
  }
  return { pid: parsed.pid, comm: parsed.comm, argv0, argv, exe, ppid: parsed.ppid, starttime: parsed.starttime };
}

/** Split a NUL-delimited cmdline. A missing trailing NUL still keeps the last arg. */
function cmdlineArgv(raw: Buffer): string[] {
  const argv: string[] = [];
  let start = 0;
  for (let i = 0; i < raw.length; i++) {
    if (raw[i] !== 0) continue;
    if (i > start) argv.push(raw.subarray(start, i).toString("utf8"));
    start = i + 1;
  }
  if (start < raw.length) argv.push(raw.subarray(start).toString("utf8"));
  return argv;
}

/** Nearest session root at or above startPid. A versioned child beats its remote-control parent. */
export function sessionRoot(startPid: number, read: ProcReader, maxDepth = SESSION_WALK_MAX): SessionIdentity | undefined {
  if (!Number.isSafeInteger(startPid) || startPid <= 1) return undefined;
  let pid = startPid;
  const seen = new Set<number>();
  for (let depth = 0; depth < maxDepth; depth++) {
    if (!Number.isSafeInteger(pid) || pid <= 1 || seen.has(pid)) return undefined;
    seen.add(pid);
    const snap = read(pid);
    if (!snap || snap.pid !== pid) return undefined;
    if (!Number.isSafeInteger(snap.starttime) || snap.starttime < 0) return undefined;
    if (isClaudeProcess(snap)) return { pid: snap.pid, starttime: snap.starttime };
    if (!Number.isSafeInteger(snap.ppid) || snap.ppid === pid) return undefined;
    pid = snap.ppid;
  }
  return undefined;
}

export function processAlive(pid: number, starttime: number, read: ProcReader = readProc): boolean {
  if (!Number.isSafeInteger(pid) || pid <= 1) return false;
  if (!Number.isSafeInteger(starttime) || starttime < 0) return false;
  const snap = read(pid);
  return !!snap && snap.pid === pid && snap.starttime === starttime;
}

/** Two reads. A reused pid has a different starttime, so the pair must agree. */
export function confirmProcess(pid: number, read: ProcReader): ProcSnap | undefined {
  const first = read(pid);
  if (!first || first.pid !== pid || !Number.isSafeInteger(first.starttime)) return undefined;
  const second = read(pid);
  if (!second || second.pid !== pid || second.starttime !== first.starttime) return undefined;
  return second;
}

const PEERCRED_PY = [
  "import socket, struct",
  "s = socket.socket(fileno=3)",
  "try:",
  "    n = struct.calcsize('3i')",
  "    pid, uid, gid = struct.unpack('3i', s.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, n))",
  "    if pid <= 0:",
  "        raise SystemExit(1)",
  "    print(f'{pid} {uid} {gid}')",
  "finally:",
  "    s.detach()",
].join("\n");

let peercredFailures = 0;

function notePeercredFailure(kind: string): void {
  peercredFailures++;
  if (peercredFailures === 1 || peercredFailures % 100 === 0) {
    console.error(`[session] peercred ${kind} (${peercredFailures})`);
  }
}

/**
 * SO_PEERCRED via /usr/bin/python3, because Node has no API for it. The
 * path is absolute so a caller-controlled PATH cannot choose the helper.
 * The request socket is an extra stdio fd. Failure is "unverified", never
 * an error for the command.
 */
export function readPeerCred(sock: Socket | undefined | null): Promise<PeerCred | undefined> {
  if (!sock || sock.destroyed) return Promise.resolve(undefined);
  return new Promise((resolve) => {
    let settled = false;
    const finish = (cred: PeerCred | undefined, kind?: string) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (!cred && kind) notePeercredFailure(kind);
      resolve(cred);
    };
    let child: ReturnType<typeof spawn>;
    try {
      child = spawn("/usr/bin/python3", ["-I", "-c", PEERCRED_PY], {
        cwd: "/",
        stdio: ["ignore", "pipe", "pipe", sock],
      });
    } catch {
      finish(undefined, "spawn");
      return;
    }
    let out = "";
    child.stdout?.on("data", (chunk: Buffer) => {
      if (out.length < 256) out += chunk.toString("utf8");
    });
    child.stderr?.on("data", () => { /* traceback is not a credential */ });
    const timer = setTimeout(() => {
      try { child.kill(); } catch { /* already gone */ }
      finish(undefined, "timeout");
    }, 1000);
    child.on("error", () => finish(undefined, "spawn"));
    child.on("close", (code) => {
      if (code !== 0) return finish(undefined, "exit");
      const match = /^(\d+) (\d+) (\d+)\s*$/.exec(out.trim());
      if (!match) return finish(undefined, "parse");
      const pid = Number(match[1]);
      const uid = Number(match[2]);
      const gid = Number(match[3]);
      if (!Number.isSafeInteger(pid) || pid <= 0 || !Number.isSafeInteger(uid) || uid < 0 || !Number.isSafeInteger(gid) || gid < 0) {
        return finish(undefined, "parse");
      }
      finish({ pid, uid, gid });
    });
  });
}

/**
 * Default callers are the `agent` user. `BROKER_CALLER_UIDS` replaces that
 * list (comma-separated). A malformed list matches nobody.
 */
export function loadExpectedUids(env: NodeJS.ProcessEnv = process.env, passwd = "/etc/passwd"): number[] {
  if (env.BROKER_CALLER_UIDS !== undefined) {
    const parts = env.BROKER_CALLER_UIDS.split(",").map((s) => s.trim()).filter((s) => s.length > 0);
    if (!parts.length) return [];
    const nums = parts.map((s) => Number(s));
    if (nums.some((n) => !Number.isSafeInteger(n) || n < 0)) return [];
    return nums;
  }
  try {
    const text = fs.readFileSync(passwd, "utf8");
    for (const line of text.split("\n")) {
      const [name, , uid] = line.split(":");
      if (name === "agent" && uid !== undefined) {
        const n = Number(uid);
        if (Number.isSafeInteger(n) && n >= 0) return [n];
      }
    }
  } catch {
    /* no passwd → no verified caller */
  }
  return [];
}

/**
 * Point the in-flight audit holder at a resolved label. `audit.log` copies
 * the holder when it writes, so lines already written keep the previous
 * label and later lines see this one.
 */
export function assignSessionAudit(holder: SessionAudit, next: SessionAudit): void {
  delete holder.id;
  delete holder.claims;
  delete holder.herdrPane;
  holder.status = next.status;
  if (next.id !== undefined) holder.id = next.id;
  if (next.claims !== undefined) holder.claims = next.claims;
  if (next.herdrPane !== undefined) holder.herdrPane = next.herdrPane;
}

/** No session root. The claim is not shown as the session. */
export function unverifiedSession(_claimedId?: string, herdrPane?: string): ResolvedSession {
  const audit: SessionAudit = { status: "unverified" };
  const label: SessionLabel = { status: "unverified" };
  if (herdrPane) {
    audit.herdrPane = herdrPane;
    label.herdrPane = herdrPane;
  }
  return { match: { status: "unverified" }, label, audit };
}

/** Drop pid and starttime before an approval frame leaves the process. */
export function sessionForWire(session: SessionLabel | undefined): { id?: string; status: SessionStatus; herdrPane?: string; claims?: string } | undefined {
  if (!session) return undefined;
  const out: { id?: string; status: SessionStatus; herdrPane?: string; claims?: string } = { status: session.status };
  if (session.id) out.id = session.id;
  if (session.herdrPane) out.herdrPane = session.herdrPane;
  if (session.claims) out.claims = session.claims;
  return out;
}

export interface SessionTrackerOptions {
  expectedUids: readonly number[];
  readProc?: ProcReader;
  peerCred?: (sock: Socket | undefined | null) => Promise<PeerCred | undefined>;
  /** Defaults to `/proc/sys/kernel/random/boot_id`. Undefined means unverified. */
  bootId?: () => string | undefined;
  /** Defaults to `/proc/uptime`. Undefined means unverified. */
  uptimeTicks?: () => number | undefined;
  maxDepth?: number;
}

export class SessionTracker {
  private mismatches = 0;
  private readonly expected: ReadonlySet<number>;
  private readonly read: ProcReader;
  private readonly creds: (sock: Socket | undefined | null) => Promise<PeerCred | undefined>;
  private readonly maxDepth: number;
  private readonly boot: () => string | undefined;
  private readonly uptime: () => number | undefined;
  private loggedNoUids = false;

  constructor(private opts: SessionTrackerOptions) {
    this.expected = new Set(opts.expectedUids);
    this.read = opts.readProc ?? readProc;
    this.creds = opts.peerCred ?? readPeerCred;
    this.boot = opts.bootId ?? readBootId;
    this.uptime = opts.uptimeTicks ?? readUptimeTicks;
    this.maxDepth = opts.maxDepth ?? SESSION_WALK_MAX;
  }

  /** Times a claim differed from the session root's own id. */
  get idMismatches(): number {
    return this.mismatches;
  }

  /**
   * `arrived` is the uptime tick count taken when the request arrived, before
   * the body was read. Omit it only when the caller has not snapped that
   * count; then this reads `/proc/uptime` now. A count that is missing or not
   * a non-negative integer leaves the request unverified.
   */
  async observe(sock: Socket | undefined | null, claimed: { session?: unknown; herdrPane?: unknown }, arrived?: number): Promise<ResolvedSession> {
    const claimedId = sanitizeSessionId(claimed.session);
    const herdrPane = sanitizeHerdrPane(claimed.herdrPane);
    const unverified = () => unverifiedSession(claimedId, herdrPane);
    if (this.expected.size === 0) {
      if (!this.loggedNoUids) {
        this.loggedNoUids = true;
        console.error("[session] no expected caller uid; every exec is unverified");
      }
      return unverified();
    }
    let cred: PeerCred | undefined;
    try {
      cred = await this.creds(sock);
    } catch {
      return unverified();
    }
    if (!cred || !this.expected.has(cred.uid)) return unverified();
    const ticks = this.ticksAt(arrived);
    if (ticks === undefined) return unverified();
    const peer = confirmProcess(cred.pid, this.read);
    if (!peer) return unverified();
    if (peer.starttime > ticks) return unverified();
    const root = sessionRoot(peer.pid, this.read, this.maxDepth);
    if (!root) return unverified();
    if (root.starttime > ticks) return unverified();
    const still = this.read(root.pid);
    if (!still || still.pid !== root.pid || still.starttime !== root.starttime) return unverified();
    let bootId: string | undefined;
    try {
      bootId = this.boot()?.toLowerCase();
    } catch {
      return unverified();
    }
    if (!bootId || !BOOT_ID_RE.test(bootId)) return unverified();
    const identity = { pid: root.pid, starttime: root.starttime, bootId };
    const ownId = sessionIdFromArgv(still.argv);
    const claimDiffers = claimedId !== undefined && claimedId !== ownId;
    // Only a root started with a real session id can contradict a claim. A bare
    // `claude` or a named `--resume` has none, so its claim is just information.
    const contradicted = claimDiffers && ownId !== undefined && SESSION_UUID_RE.test(ownId);
    const status: SessionStatus = contradicted ? "mismatch" : "verified";
    if (contradicted) this.mismatches++;
    const id = sessionDisplayId(ownId, identity.pid);
    const claims = claimDiffers ? shortSessionId(claimedId) : undefined;
    const audit: SessionAudit = { status, id };
    const label: SessionLabel = { status, id, pid: identity.pid, starttime: identity.starttime, bootId };
    if (claims) {
      audit.claims = claims;
      label.claims = claims;
    }
    if (herdrPane) {
      audit.herdrPane = herdrPane;
      label.herdrPane = herdrPane;
    }
    return { match: { status, identity }, label, audit };
  }

  /** The arrival snapshot wins. A later uptime read must not admit a new process. */
  private ticksAt(arrived: number | undefined): number | undefined {
    try {
      const ticks = arrived !== undefined ? arrived : this.uptime();
      if (typeof ticks !== "number" || !Number.isSafeInteger(ticks) || ticks < 0) return undefined;
      return ticks;
    } catch {
      return undefined;
    }
  }
}
