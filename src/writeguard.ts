// Write-with-approval path policy + diff rendering for ordinary (non-boundary)
// files. The broker writes a file AS its own user after an approval that
// shows a diff. Boundary files are HARD-refused regardless of approval.
//
// DENY ROOTS are checked FIRST and take precedence over ALLOW ROOTS: a path that
// sits inside an allowed write root is STILL denied if it (or a path segment of
// it) matches a deny rule. ALLOW ROOTS come from WRITE_ALLOW_ROOTS (colon-
// separated absolute paths); if unset/empty, ALL writes are refused (fail closed).
import * as fs from "node:fs";
import * as path from "node:path";

export interface ResolvedDest {
  // The realpath we will actually write to (symlinks resolved). For a new file
  // this is realpath(dirname) joined with basename.
  realPath: string;
  exists: boolean;
}

export interface PathDecision {
  ok: boolean;
  status?: number; // set when !ok
  error?: string; // set when !ok
}

// Absolute deny roots: dest realpath equal to or under any of these is refused.
const DENY_ROOTS: string[] = [
  "/etc",
  "/usr",
  "/bin",
  "/sbin",
  "/lib",
  "/lib64",
  "/boot",
  "/root",
  "/usr/local/bin",
  "/etc/systemd",
  "/lib/systemd",
];

// Path SEGMENTS that, if present anywhere in the dest realpath, make it a boundary
// file (e.g. ~/.ssh/authorized_keys, ~/.config/op/..., ~/.config/systemd/...).
const DENY_SEGMENTS = new Set<string>([
  ".ssh",
  ".gnupg",
  ".claude",
  "op", // covers ~/.config/op (paired with the .config parent check below)
  "systemd", // covers ~/.config/systemd and any */systemd unit dir
]);

// Basenames that are always boundary files regardless of location.
function isBoundaryBasename(base: string): boolean {
  return (
    base.endsWith(".env") ||
    base === "policy.yaml" ||
    base === "grants.json" ||
    base === "settings.json" ||
    base === ".credentials.json"
  );
}

function isUnderOrEqual(target: string, root: string): boolean {
  const t = path.resolve(target);
  const r = path.resolve(root);
  return t === r || t.startsWith(r + path.sep);
}

function segments(p: string): string[] {
  return p.split(path.sep).filter(Boolean);
}

/**
 * Resolve the destination's realpath. If the file exists, realpath(file). If not,
 * realpath(dirname) joined with basename. Throws if the dirname doesn't exist or
 * resolution fails — the caller turns that into a 400.
 */
export function resolveDest(destPath: string): ResolvedDest {
  const abs = path.resolve(destPath);
  if (fs.existsSync(abs)) {
    return { realPath: fs.realpathSync(abs), exists: true };
  }
  const dir = path.dirname(abs);
  const realDir = fs.realpathSync(dir); // throws if dir doesn't exist
  return { realPath: path.join(realDir, path.basename(abs)), exists: false };
}

/**
 * True if `p` (resolved to an absolute path) is a BOUNDARY location the agent must
 * never touch — the broker's own dir (holds the SA-token .env), system dirs, or a
 * secret dotfile/dir (.ssh/.gnupg/.claude/.config/op/.config/gh) or secret basename
 * (*.env / policy.yaml / settings.json / .credentials.json). Shared by the write
 * guard AND the read/command guard: brokered commands run AS the broker user, so an
 * allow-listed `cat <broker .env>` would otherwise exfil the master 1Password
 * service-account tokens straight to the agent. This is the cure for that.
 */
export function touchesBoundary(p: string, brokerDir: string): boolean {
  const abs = path.resolve(p);
  const base = path.basename(abs);
  for (const root of [brokerDir, ...DENY_ROOTS]) {
    if (root && isUnderOrEqual(abs, root)) return true;
  }
  const segs = segments(abs);
  for (let i = 0; i < segs.length; i++) {
    const seg = segs[i]!;
    if (seg === ".ssh" || seg === ".gnupg" || seg === ".claude") return true;
    if (seg === "systemd") return true; // ~/.config/systemd + any */systemd unit dir
    // 1Password CLI config (~/.config/op) and gh auth (~/.config/gh) hold tokens.
    if ((seg === "op" || seg === "gh") && i > 0 && segs[i - 1] === ".config") return true;
  }
  return isBoundaryBasename(base);
}

/**
 * Decide whether `realPath` may be written. brokerDir is the broker's own
 * directory (always a deny root). allowRoots come from WRITE_ALLOW_ROOTS.
 * Deny (boundary) check wins over allow roots.
 */
export function checkWritePath(
  realPath: string,
  brokerDir: string,
  allowRoots: string[],
): PathDecision {
  if (touchesBoundary(realPath, brokerDir)) return boundary();

  // --- ALLOW ROOTS ---
  if (!allowRoots.length) {
    return { ok: false, status: 403, error: "no write roots configured" };
  }
  const allowed = allowRoots.some((root) => isUnderOrEqual(realPath, root));
  if (!allowed) {
    return { ok: false, status: 403, error: "path not in an allowed write root" };
  }

  return { ok: true };
}

function boundary(): PathDecision {
  return {
    ok: false,
    status: 403,
    error: "boundary file — not writable by the agent, even with approval",
  };
}

// Resolve a command argument to an absolute candidate path relative to the
// command's cwd, expanding ~ / ~user (argv-direct exec doesn't shell-expand ~,
// but we expand anyway as defense-in-depth). Returns null for empty args.
function resolveCandidate(arg: string, cwd: string): string | null {
  if (!arg) return null;
  let p = arg;
  if (p === "~") p = process.env.HOME || "/root";
  else if (p.startsWith("~/")) p = path.join(process.env.HOME || "/root", p.slice(2));
  else if (p.startsWith("~")) {
    const m = /^~([^/]+)(\/.*)?$/.exec(p);
    if (m) p = path.join("/home", m[1]!, m[2] || "");
  }
  return path.isAbsolute(p) ? path.resolve(p) : path.resolve(cwd, p);
}

/**
 * Read/command guard. Brokered commands run AS the broker user, so an allow-listed
 * read (`cat`, `ls`, `head`, …) could otherwise reach the broker's own secrets and
 * exfil them to the agent. Reject if the command's cwd OR any argument resolves
 * (lexically or via its symlink target) to a boundary path. Returns the offending
 * path, or null if the command is clear. Applied to EVERY /exec, ahead of policy.
 */
export function commandTouchesBoundary(
  argv: string[],
  cwd: string,
  brokerDir: string,
): string | null {
  const candidates: string[] = [cwd];
  for (const a of argv) {
    const c = resolveCandidate(a, cwd);
    if (c) candidates.push(c);
  }
  for (const c of candidates) {
    let real = c;
    try { real = fs.realpathSync(c); } catch { /* nonexistent → check lexical only */ }
    if (touchesBoundary(c, brokerDir) || touchesBoundary(real, brokerDir)) return c;
  }
  return null;
}

/** Parse WRITE_ALLOW_ROOTS (colon-separated absolute paths). */
export function parseAllowRoots(raw: string | undefined): string[] {
  if (!raw) return [];
  return raw
    .split(":")
    .map((s) => s.trim())
    .filter((s) => s.length > 0 && path.isAbsolute(s))
    .map((s) => {
      // Resolve allow roots through realpath when possible so symlinked roots
      // compare correctly against a resolved dest. Fall back to the literal path.
      try {
        return fs.realpathSync(s);
      } catch {
        return path.resolve(s);
      }
    });
}

const DIFF_MAX_CHARS = 3000;
const DIFF_MAX_LINES = 60;

/**
 * A simple line diff: removed lines prefixed `-`, added `+`, unchanged ` `.
 * Not a true LCS diff — a coarse prefix/suffix-trimmed comparison that's plenty
 * for a human approving a write. Truncated to ~3000 chars / ~60 lines.
 */
export function renderDiff(oldContent: string | null, newContent: string): string {
  const oldLines = oldContent === null ? null : oldContent.split("\n");
  const newLines = newContent.split("\n");

  const out: string[] = [];
  if (oldLines === null) {
    out.push("(new file)");
    for (const l of newLines) out.push(`+${l}`);
  } else {
    // Trim common prefix/suffix to keep context tight, then show removed vs added.
    let start = 0;
    while (start < oldLines.length && start < newLines.length && oldLines[start] === newLines[start]) {
      start++;
    }
    let endOld = oldLines.length - 1;
    let endNew = newLines.length - 1;
    while (endOld >= start && endNew >= start && oldLines[endOld] === newLines[endNew]) {
      endOld--;
      endNew--;
    }
    const ctx = 3;
    const ctxStart = Math.max(0, start - ctx);
    for (let i = ctxStart; i < start; i++) out.push(` ${oldLines[i]}`);
    for (let i = start; i <= endOld; i++) out.push(`-${oldLines[i]}`);
    for (let i = start; i <= endNew; i++) out.push(`+${newLines[i]}`);
    const ctxEnd = Math.min(oldLines.length - 1, endOld + ctx);
    for (let i = endOld + 1; i <= ctxEnd; i++) out.push(` ${oldLines[i]}`);
    if (out.length === 0) out.push("(no changes)");
  }

  return truncateDiff(out);
}

function truncateDiff(lines: string[]): string {
  let truncated = false;
  let kept = lines;
  if (kept.length > DIFF_MAX_LINES) {
    kept = kept.slice(0, DIFF_MAX_LINES);
    truncated = true;
  }
  let text = kept.join("\n");
  if (text.length > DIFF_MAX_CHARS) {
    text = text.slice(0, DIFF_MAX_CHARS);
    truncated = true;
  }
  if (truncated) text += "\n(diff truncated)";
  return text;
}
