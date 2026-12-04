import { chmodSync, mkdtempSync, rmSync, symlinkSync, writeFileSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { CURL_HOME, GIT_CONFIG, hostFilesFor, hostIsolationProblem, isolationMode, runnerArgv, runnerIsolation } from "../src/isolation.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const DIR = "/srv/empty";
const RUNNER_HOME = "/home/runner";
const credentialed = (cmd: string) => runnerIsolation(cmd, DIR, "credentialed", RUNNER_HOME);
const has = (env: string[], entry: string) => env.includes(entry);
const varNames = (env: string[]) => env.map((e) => e.slice(0, e.indexOf("=")));

ok("op refs make a run credentialed", isolationMode(1, 0, false) === "credentialed");
ok("--aws STS env alone makes a run credentialed", isolationMode(0, 3, false) === "credentialed");
ok("credentialed wins over isolatedHome", isolationMode(2, 0, true) === "credentialed");
ok("an auto-read with no credentials is home mode", isolationMode(0, 0, true) === "home");
ok("anything else is untouched", isolationMode(0, 0, false) === "none");

ok("mode none adds nothing", JSON.stringify(runnerIsolation("flyio", DIR, "none", RUNNER_HOME)) === JSON.stringify({ freshDirs: [], env: [] }));

const home = runnerIsolation("gh", DIR, "home", RUNNER_HOME);
ok("mode home points exactly the six home vars at the empty dir",
  JSON.stringify(home.env) === JSON.stringify(["HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GH_CONFIG_DIR"].map((v) => `${v}=${DIR}`)));
ok("mode home takes no fresh dirs, even for crunchy", runnerIsolation("crunchy", DIR, "home", RUNNER_HOME).freshDirs.length === 0);

const rwx = credentialed("rwx");
for (const v of ["HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GH_CONFIG_DIR", "DOCKER_CONFIG"]) {
  ok(`credentialed: ${v} is the empty dir`, has(rwx.env, `${v}=${DIR}`));
}
ok("credentialed: CURL_HOME is the root-owned curlhome", has(rwx.env, `CURL_HOME=${CURL_HOME}`) && CURL_HOME === "/etc/the-broker/curlhome");
ok("credentialed: aws config and credentials files are /dev/null", has(rwx.env, "AWS_CONFIG_FILE=/dev/null") && has(rwx.env, "AWS_SHARED_CREDENTIALS_FILE=/dev/null"));
ok("credentialed: git reads the root-owned gitconfig", has(rwx.env, `GIT_CONFIG_GLOBAL=${GIT_CONFIG}`) && GIT_CONFIG === "/etc/the-broker/gitconfig");
ok("credentialed: psql, kubectl, python, npm config are neutralised",
  ["PSQLRC=/dev/null", "KUBECTL_KUBERC=false", "PYTHONNOUSERSITE=1", "NPM_CONFIG_USERCONFIG=/dev/null"].every((e) => has(rwx.env, e)));
ok("credentialed: the wrapper audit log is pinned under the runner's home", has(rwx.env, `AGENT_GH_AUDIT=${RUNNER_HOME}/.local/state/agent-gh-audit.jsonl`));
ok("credentialed: FLY_CONFIG_DIR is the runner's existing .fly, not a fresh dir", has(rwx.env, `FLY_CONFIG_DIR=${RUNNER_HOME}/.fly`) && credentialed("flyio").freshDirs.length === 0);
ok("credentialed: a tool with no table entry gets no fresh dirs", rwx.freshDirs.length === 0);
ok("credentialed: no variable is set twice", new Set(varNames(rwx.env)).size === rwx.env.length);

const crunchy = credentialed("crunchy");
ok("crunchy gets a fresh XDG_CONFIG_HOME instead of the empty dir", JSON.stringify(crunchy.freshDirs) === JSON.stringify(["XDG_CONFIG_HOME"]) && !varNames(crunchy.env).includes("XDG_CONFIG_HOME") && has(crunchy.env, `XDG_CACHE_HOME=${DIR}`));
const gh = credentialed("gh");
ok("gh gets a fresh XDG_CACHE_HOME instead of the empty dir", JSON.stringify(gh.freshDirs) === JSON.stringify(["XDG_CACHE_HOME"]) && !varNames(gh.env).includes("XDG_CACHE_HOME") && has(gh.env, `XDG_CONFIG_HOME=${DIR}`));
for (const cmd of ["/usr/bin/gh", "/usr/local/bin/crunchy", "crunchy2", "flyio", "constructor", "toString", "__proto__"]) {
  ok(`the fresh-dir table matches exact argv0 only: ${cmd}`, credentialed(cmd).freshDirs.length === 0);
}

const W = ["/usr/local/bin/broker-umask-exec"];
const setenvs = (argv: string[]) => argv.flatMap((a, i) => (argv[i - 1] === "--setenv" ? [a] : []));
const crunchyArgv = runnerArgv(W, crunchy, "crunchy", ["list"]);
const dashes = crunchyArgv.indexOf("--");
ok("a credentialed run is the front-end, --setenv pairs, --fresh-dir, a mandatory --, then the command",
  crunchyArgv[0] === W[0] && crunchyArgv[1] === "--setenv" && crunchyArgv.slice(dashes).join(" ") === "-- crunchy list" && crunchyArgv[dashes - 2] === "--fresh-dir" && crunchyArgv[dashes - 1] === "XDG_CONFIG_HOME", crunchyArgv.join(" "));
ok("every env entry rides --setenv, and /usr/bin/env is never used", JSON.stringify(setenvs(crunchyArgv)) === JSON.stringify(crunchy.env) && !crunchyArgv.includes("/usr/bin/env"));
const hostile = runnerArgv(W, rwx, "--fresh-dir", ["HOME=/home/agentrun", "--setenv", "x"]);
ok("a hostile argv0 and args stay after the --, as the command", hostile.slice(hostile.indexOf("--") + 1).join("|") === "--fresh-dir|HOME=/home/agentrun|--setenv|x");
ok("only the runner's own flags precede the --", hostile.slice(1, hostile.indexOf("--")).every((a, i) => (i % 2 === 0 ? a === "--setenv" : a.includes("="))));
ok("an auto-read is the same shape with the six home vars only", runnerArgv(W, home, "gh", ["pr", "list"]).join(" ") === `${W[0]} ${home.env.map((e) => `--setenv ${e}`).join(" ")} -- gh pr list`);
ok("a plain run is front-end plus the command, untouched", runnerArgv(W, runnerIsolation("flyio", DIR, "none", RUNNER_HOME), "flyio", ["status"]).join(" ") === `${W[0]} flyio status`);
ok("args are passed through verbatim after the command", runnerArgv(W, rwx, "rwx", ["a b", "--x=;"]).slice(-3).join("|") === "rwx|a b|--x=;");

const root = mkdtempSync(join(tmpdir(), "iso-host-"));
const uid = process.getuid!();
const file = (name: string, mode: number) => {
  const p = join(root, name);
  writeFileSync(p, "x");
  chmodSync(p, mode);
  return p;
};
const good = file("good", 0o755);
ok("a regular, owned, non-writable file passes", hostIsolationProblem([good], uid) === null);
ok("a file owned by someone else is refused", (hostIsolationProblem([good], uid + 1) ?? "").includes("owned by uid"));
ok("a group-writable file is refused", (hostIsolationProblem([file("gw", 0o775)], uid) ?? "").includes("writable"));
ok("a world-writable file is refused", (hostIsolationProblem([file("ow", 0o757)], uid) ?? "").includes("writable"));
ok("a missing file is refused", (hostIsolationProblem([join(root, "nope")], uid) ?? "").includes("cannot be read"));
symlinkSync(good, join(root, "link"));
ok("a symlink is refused even when its target is fine", (hostIsolationProblem([join(root, "link")], uid) ?? "").includes("not a regular file"));
mkdirSync(join(root, "dir"));
ok("a directory is refused", (hostIsolationProblem([join(root, "dir")], uid) ?? "").includes("not a regular file"));
ok("the first problem wins and names the install script and the file", (hostIsolationProblem([good, join(root, "nope")], uid) ?? "").startsWith("host isolation not installed: run deploy/install-isolation.sh (") && (hostIsolationProblem([good, join(root, "nope")], uid) ?? "").includes("nope"));
ok("mode none needs nothing", hostFilesFor("none", "/f", "/r").length === 0);
ok("home mode needs the front-end and runner.py", JSON.stringify(hostFilesFor("home", "/f", "/r")) === JSON.stringify(["/f", "/r"]));
ok("credentialed mode also needs the curlhome .curlrc and the gitconfig", JSON.stringify(hostFilesFor("credentialed", "/f", "/r")) === JSON.stringify(["/f", "/r", `${CURL_HOME}/.curlrc`, GIT_CONFIG]));
rmSync(root, { recursive: true, force: true });

console.log(`\n${n} assertions executed, ${failed} failed`);
process.exit(failed ? 1 : 0);
