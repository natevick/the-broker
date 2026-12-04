import * as fs from "node:fs";

export const HOST_ETC = process.env.BROKER_HOST_ETC || "/etc/the-broker";
export const CURL_HOME = `${HOST_ETC}/curlhome`;
export const GIT_CONFIG = `${HOST_ETC}/gitconfig`;

export type IsolationMode = "none" | "home" | "credentialed";

export interface RunnerIsolation {
  freshDirs: string[];
  env: string[];
}

const HOME_VARS = ["HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GH_CONFIG_DIR"];

const FRESH_DIR_VARS = new Map<string, string[]>([
  ["crunchy", ["XDG_CONFIG_HOME"]],
  ["gh", ["XDG_CACHE_HOME"]],
]);

const CREDENTIALED_FIXED_ENV = [
  `CURL_HOME=${CURL_HOME}`,
  `GIT_CONFIG_GLOBAL=${GIT_CONFIG}`,
  "AWS_CONFIG_FILE=/dev/null",
  "AWS_SHARED_CREDENTIALS_FILE=/dev/null",
  "PSQLRC=/dev/null",
  "KUBECTL_KUBERC=false",
  "PYTHONNOUSERSITE=1",
  "NPM_CONFIG_USERCONFIG=/dev/null",
];

export function isolationMode(refCount: number, injectedCount: number, isolatedHome: boolean): IsolationMode {
  if (refCount > 0 || injectedCount > 0) return "credentialed";
  return isolatedHome ? "home" : "none";
}

export function runnerIsolation(cmd: string, emptyDir: string, mode: IsolationMode, runnerHome: string): RunnerIsolation {
  if (mode === "none") return { freshDirs: [], env: [] };
  const freshDirs = mode === "credentialed" ? FRESH_DIR_VARS.get(cmd) ?? [] : [];
  const env = HOME_VARS.filter((name) => !freshDirs.includes(name)).map((name) => `${name}=${emptyDir}`);
  if (mode === "credentialed") {
    env.push(
      ...CREDENTIALED_FIXED_ENV,
      `DOCKER_CONFIG=${emptyDir}`,
      `FLY_CONFIG_DIR=${runnerHome}/.fly`,
      `AGENT_GH_AUDIT=${runnerHome}/.local/state/agent-gh-audit.jsonl`,
    );
  }
  return { freshDirs, env };
}

export function runnerArgv(wrapper: string[], isolation: RunnerIsolation, cmd: string, args: string[]): string[] {
  const flags = [
    ...isolation.env.flatMap((entry) => ["--setenv", entry]),
    ...(isolation.freshDirs.length ? ["--fresh-dir", isolation.freshDirs.join(",")] : []),
  ];
  return flags.length ? [...wrapper, ...flags, "--", cmd, ...args] : [...wrapper, cmd, ...args];
}

export function hostFilesFor(mode: IsolationMode, frontEnd: string, runnerPy: string): string[] {
  if (mode === "none") return [];
  const runner = [frontEnd, runnerPy];
  return mode === "home" ? runner : [...runner, `${CURL_HOME}/.curlrc`, GIT_CONFIG];
}

export function hostIsolationProblem(files: string[], ownerUid: number): string | null {
  for (const file of files) {
    let reason: string | null = null;
    try {
      const st = fs.lstatSync(file);
      if (!st.isFile()) reason = "is not a regular file";
      else if (st.uid !== ownerUid) reason = `is owned by uid ${st.uid}, not ${ownerUid}`;
      else if ((st.mode & 0o022) !== 0) reason = "is group- or world-writable";
    } catch (e) {
      reason = `cannot be read (${(e as NodeJS.ErrnoException).code ?? "error"})`;
    }
    if (reason) return `host isolation not installed: run deploy/install-isolation.sh (${file} ${reason})`;
  }
  return null;
}
