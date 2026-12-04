// Host-native replacement for eldar's docker.ts.
//
// The broker process runs AS the privileged exec identity (operator in
// production). Commands are spawned with the broker's own uid; the agent (agent)
// runs as a DIFFERENT uid and cannot read /proc/<pid>/environ of a operator-owned
// process — so injected secrets are never visible to the agent.
//
// CREDENTIAL RESOLUTION: 1Password Environments hand back `op://...` *references*,
// not secret values (`op environment read` does NOT resolve them). So a
// credentialed command is run UNDER `op run --env-file=<refs> -- <argv>`: op
// resolves the references, decrypts the secrets IN MEMORY, injects them into the
// child process's env, and they vanish when it exits. The broker never holds the
// resolved secret — only the references (which are not secret) are written to a
// short-lived temp env-file (0600), removed when the child exits. op's output
// masking stays ON so a secret that leaks to stdout/stderr is concealed before the
// broker returns output to the agent.
//
// SECURITY: commands are executed as ARGV DIRECTLY with shell:false (and after
// `op run --`, op execs argv directly too — no shell). No shell ever interprets
// the command string, so metacharacters in the agent's args (`;` `&&` `|` `$()`
// `` ` ``) are literal arguments, NOT operators. (The earlier `sh -c "<joined>"`
// form was a shell-injection hole — never reintroduce a shell-string exec path.)
import { spawn } from "node:child_process";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { hostFilesFor, hostIsolationProblem, isolationMode, runnerArgv, runnerIsolation, type IsolationMode } from "./isolation.js";

export interface ExecResult {
  exitCode: number;
  stdout: string;
  stderr: string;
}

export interface ExecOpts {
  refs?: Record<string, string>; // KEY -> op:// reference (NOT secret values)
  opToken?: string;              // 1P service-account token used by `op run` to resolve refs
  // Already-resolved secret VALUES (AWS STS creds). Ride the environment through
  // sudo --preserve-env, never argv: /proc/<pid>/cmdline is world-readable,
  // /proc/<pid>/environ is not, and the broker's uid is not the agent's.
  env?: Record<string, string>;
  isolatedHome?: boolean;
}

const BASE_ENV: Record<string, string> = {
  PATH: process.env.PATH || "/usr/local/bin:/usr/bin:/bin",
  HOME: process.env.HOME || "/tmp",
};
const OP_BIN = process.env.OP_PATH || "op";

// Brokered commands run as this UNPRIVILEGED user — NOT the broker's own identity —
// so they cannot read the broker's secret files (the SA-token .env, ssh/gnupg/gh).
// The broker (operator) drops to it via `sudo -n -u <RUNNER>`, which requires a
// sudoers rule:  <broker-user> ALL=(<RUNNER>) NOPASSWD:SETENV: ALL
// Injected creds are carried in via --preserve-env (the ENVIRONMENT, never argv —
// argv is world-readable in /proc, env is not). This is the structural fix that
// replaces the path-guard tripwire: file exfil is denied by the kernel, not policy.
const RUNNER = process.env.BROKER_RUNNER_USER || "agentrun";
const RUNNER_HOME = process.env.BROKER_RUNNER_HOME || `/home/${RUNNER}`;
const RUNNER_PY = process.env.BROKER_RUNNER_PY || "/usr/local/lib/the-broker/runner.py";
const HOST_OWNER_UID = Number(process.env.BROKER_HOST_OWNER_UID ?? 0);
const HOST_CHECK_TTL_MS = 5_000;

// sudo clamps the child's umask to >=022 (sudoers default), which strips
// group-write from files the runner creates in the shared workspace — the
// setgid dirs under /srv/agent only inherit group OWNERSHIP, not write. The
// root-owned wrapper restores umask 002 inside the runner's process, then
// execs argv verbatim (no shell). If the wrapper isn't installed, commands run
// without it: permissions degrade back to 022, nothing breaks.
const UMASK_WRAPPER = process.env.BROKER_UMASK_WRAPPER || "/usr/local/bin/broker-umask-exec";
const RUNNER_PREFIX: string[] = fs.existsSync(UMASK_WRAPPER) ? [UMASK_WRAPPER] : [];

const hostChecks = new Map<IsolationMode, { at: number; problem: string | null }>();

function hostProblem(mode: IsolationMode): string | null {
  const cached = hostChecks.get(mode);
  if (cached && Date.now() - cached.at < HOST_CHECK_TTL_MS) return cached.problem;
  const problem = hostIsolationProblem(hostFilesFor(mode, UMASK_WRAPPER, RUNNER_PY), HOST_OWNER_UID);
  hostChecks.set(mode, { at: Date.now(), problem });
  return problem;
}

export function ensureEmptyCwd(dir: string): void {
  fs.mkdirSync(dir, { recursive: true, mode: 0o755 });
  // mkdir's mode is filtered by the process umask; the runner (agentrun) and op
  // both need to chdir here, so set it outright.
  fs.chmodSync(dir, 0o755);
}

export function verifyPinnedCwd(dir: string): { cwd: string } | { error: string } {
  const brokerUid = process.getuid?.();
  try {
    const st = fs.lstatSync(dir);
    if (!st.isDirectory()) return { error: `pinned cwd ${dir} is not a directory` };
    if (st.uid !== brokerUid) return { error: `pinned cwd ${dir} is not owned by the broker user` };
    if ((st.mode & 0o022) !== 0) return { error: `pinned cwd ${dir} is group- or world-writable` };
    if ((st.mode & 0o111) !== 0o111) return { error: `pinned cwd ${dir} is not searchable by everyone (mode ${(st.mode & 0o777).toString(8)}); expected 0755` };
    if (fs.readdirSync(dir).length > 0) return { error: `pinned cwd ${dir} is not empty` };
    const real = fs.realpathSync(dir);
    for (let ancestor = path.dirname(real); ; ancestor = path.dirname(ancestor)) {
      const a = fs.statSync(ancestor);
      if (a.uid !== 0 && a.uid !== brokerUid) return { error: `pinned cwd ancestor ${ancestor} is owned by uid ${a.uid}, not root or the broker user` };
      if ((a.mode & 0o022) !== 0) return { error: `pinned cwd ancestor ${ancestor} is group- or world-writable` };
      if (ancestor === "/") break;
    }
    return { cwd: real };
  } catch (e) {
    return { error: `pinned cwd ${dir} cannot be verified: ${(e as Error)?.message ?? e}` };
  }
}

export class HostExec {
  constructor(private readonly emptyCwd: string) {}

  /**
   * Execute argv[0] with argv[1..] verbatim, no shell. If `opts.refs` (op://
   * references) + `opts.opToken` are given, the command runs under
   * `op run --env-file` so the references resolve to real secrets inside the
   * child only. Resolves with exit code + captured stdout/stderr; never rejects.
   */
  exec(argv: string[], opts: ExecOpts = {}): Promise<ExecResult> {
    return new Promise((resolve) => {
      const [cmd, ...args] = argv;
      if (!cmd) {
        resolve({ exitCode: 127, stdout: "", stderr: "empty command" });
        return;
      }
      const pinned = verifyPinnedCwd(this.emptyCwd);
      if ("error" in pinned) {
        resolve({ exitCode: 126, stdout: "", stderr: `refused to spawn: ${pinned.error}` });
        return;
      }
      const cwd = pinned.cwd;
      const refs = opts.refs ?? {};
      const hasRefs = Object.keys(refs).length > 0;
      const injected = opts.env ?? {};
      const injectedKeys = Object.keys(injected);
      const mode = isolationMode(Object.keys(refs).length, injectedKeys.length, opts.isolatedHome ?? false);
      const missingHost = hostProblem(mode);
      if (missingHost) {
        resolve({ exitCode: 126, stdout: "", stderr: `refused to spawn: ${missingHost}` });
        return;
      }
      const isolation = runnerIsolation(cmd, cwd, mode, RUNNER_HOME);
      const runnerCommand = runnerArgv(RUNNER_PREFIX, isolation, cmd, args);

      const collect = (child: ReturnType<typeof spawn>, onClose: () => void) => {
        void capture(child).then((r) => {
          onClose();
          resolve(r);
        });
      };

      // Credentialed path: resolve references inside the child via `op run`.
      if (hasRefs && opts.opToken) {
        let tmpDir: string;
        try {
          tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "broker-refs-"));
        } catch (e) {
          resolve({ exitCode: 127, stdout: "", stderr: `temp env-file dir failed: ${(e as Error)?.message ?? e}` });
          return;
        }
        const cleanup = () => { try { fs.rmSync(tmpDir, { recursive: true, force: true }); } catch {} };
        const envFile = path.join(tmpDir, "refs.env");
        try {
          // Only NON-secret references are written here (e.g. KEY=op://vault/item/field).
          const lines = Object.entries(refs).map(([k, v]) => `${k}=${v}`).join("\n") + "\n";
          fs.writeFileSync(envFile, lines, { mode: 0o600 });
        } catch (e) {
          cleanup();
          resolve({ exitCode: 127, stdout: "", stderr: `temp env-file write failed: ${(e as Error)?.message ?? e}` });
          return;
        }
        // op run resolves op:// refs into env, then `sudo` drops to the
        // unprivileged RUNNER carrying ONLY the cred vars (--preserve-env, so they
        // ride the env not argv), then runs argv directly (no shell). The command
        // gets the creds but runs as a user that can't read the broker's files.
        const credKeys = [...Object.keys(refs), ...injectedKeys].join(",");
        const opArgv = [
          "run", `--env-file=${envFile}`, "--",
          "sudo", "-n", `--preserve-env=${credKeys}`, "-u", RUNNER, "--",
          ...runnerCommand,
        ];
        const child = spawn(OP_BIN, opArgv, {
          env: { ...BASE_ENV, ...injected, OP_SERVICE_ACCOUNT_TOKEN: opts.opToken },
          cwd,
          shell: false,
        });
        collect(child, cleanup);
        return;
      }

      // No 1Password refs → still run as the unprivileged RUNNER (so reads can't
      // reach the broker's files). Directly-injected values (AWS) still ride
      // --preserve-env; with none, this is the original plain path.
      const sudoArgs = injectedKeys.length
        ? ["-n", `--preserve-env=${injectedKeys.join(",")}`, "-u", RUNNER, "--", ...runnerCommand]
        : ["-n", "-u", RUNNER, "--", ...runnerCommand];
      const child = spawn("sudo", sudoArgs, { env: { ...BASE_ENV, ...injected }, cwd, shell: false });
      collect(child, () => {});
    });
  }

  execRoot(wrapper: string, wrapperArgs: string[], argv: string[]): Promise<ExecResult> {
    const child = spawn("sudo", ["-n", "--", wrapper, ...wrapperArgs, "--", ...argv], {
      env: BASE_ENV,
      cwd: "/",
      shell: false,
      stdio: ["ignore", "pipe", "pipe"],
    });
    return capture(child);
  }
}

function capture(child: ReturnType<typeof spawn>): Promise<ExecResult> {
  return new Promise((resolve) => {
    const out: Buffer[] = [];
    const err: Buffer[] = [];
    child.stdout?.on("data", (c: Buffer) => out.push(c));
    child.stderr?.on("data", (c: Buffer) => err.push(c));
    child.on("close", (code) => {
      resolve({
        exitCode: code ?? 1,
        stdout: Buffer.concat(out).toString("utf-8"),
        stderr: Buffer.concat(err).toString("utf-8"),
      });
    });
    child.on("error", (e) => {
      resolve({ exitCode: 127, stdout: "", stderr: (e as Error)?.message ?? String(e) });
    });
  });
}
