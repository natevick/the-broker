// Allow/ask/deny engine. Re-reads the YAML every eval so policy edits are live.
// A file rule whose action is deny wins before any runtime "allow-always"
// rule. Runtime rules may only upgrade ask to allow. They never override deny.
//
// MATCHING:
//   - allow and ask match the real argv token-wise. A pattern is split on
//     whitespace. `*` inside a token stays inside that one argv token. A bare
//     `*` is one argv token that does not start with `-`. A trailing `**` is
//     the remaining positional argv, and none of those tokens may start with
//     `-`. Options have to be written out literally. `**` anywhere but last
//     fails lint. Callers that have the real argv pass it as an array;
//     evaluate() never joins that array and splits it again. A string argument
//     is the canary / test form and is split on whitespace.
//   - An allow rule may list `options:` (long option -> `switch` or a value
//     pattern). Those options match in any order, once each; `match` then
//     names positionals only. See optionsArgvMatches.
//   - A pattern token wrapped in double quotes is one literal argv token (spaces
//     and `*` included, escapes `\"` and `\\`). parsePattern() is the single
//     tokenizer for lint, matching, the canary probe and grants. Deny patterns
//     refuse quotes.
//   - deny keeps the old joined-string glob (`*` spans tokens). Narrowing a
//     deny would loosen the gate. A deny rule may opt into the token matcher
//     with `argv: true`; the two rwx bare-form denies do.
//
// LINTER: every (re)load is validated BEFORE adoption. Checks:
//   (a) default must be `ask` or `deny` — never `allow`.
//   (b) CANARY BATTERY — a hardcoded list of commands that must NEVER resolve to
//       `allow`. Each canary is run through the SAME matching logic evaluate()
//       uses; if any resolves to `allow`, the policy has a bypass hole and is
//       rejected.
//   (c) `**` only as the final pattern token.
// On INVALID: if a previously-validated ruleset is cached, keep using it and
// loudly log which check failed; if there is no prior good policy (first load),
// FAIL CLOSED — evaluate() returns "deny" for everything. We never throw, so
// /status stays up and the agent gets clear denials.
//
// To avoid re-linting on every eval, the validated ruleset is cached keyed by a
// signature (file size + mtime). On an unchanged file we reuse the cache; only a
// content/mtime change triggers a re-parse + re-lint.
import { readFileSync, statSync } from "node:fs";
import yaml from "js-yaml";

const UNPRINTABLE = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;

export type Action = "allow" | "ask" | "deny";

/** Real argv, or a canary/test command line whose tokens contain no spaces. */
export type CommandInput = string | readonly string[];

/** One literal subcommand token: letters, digits, `_`, `-`. Uppercase stays,
 *  so `GET` and `GRAPHQL-READ` match. A dot (`deps.get`, `phx.server`) does not. */
const ALLOW_ALWAYS_TOKEN = /^[A-Za-z][A-Za-z0-9_-]*$/;
/** The one composio-api POST the file allows. Never `POST **`. */
const COMPOSIO_SEARCH_PATH = "/tools/execute/COMPOSIO_SEARCH_TOOLS";

/**
 * Read-only argv prefixes Allow Always may install, as `<argv0> <prefix> **`.
 * Longest matching prefix wins, and the match is exact: `flyio m` is not
 * `flyio machine`, and `flyio machine exec` matches no prefix.
 * Absent tools (docker, npm, mix, cargo, kubectl, kamal, shells, and anything
 * not listed) are refused by argv0. A blocklist left every other subcommand
 * installable, including `docker container run`.
 * Paths are the read rules in policy.yaml, except git (the review's read
 * list) and aws (a predicate, not a fixed list). `crunchy psql` is absent:
 * the file allow is one literal SQL statement, and `crunchy psql **` is not.
 */
const ALLOW_ALWAYS_READ: ReadonlyMap<string, readonly (readonly string[])[]> = new Map([
  ["git", [
    ["status"], // working tree; prints state
    ["log"], // commit history
    ["diff"], // compares trees
    ["show"], // prints one object
    // `git branch <name>` creates a local ref. `-d`/`-D`/`-m`/`-c` are
    // options, and `**` does not match them. The review includes `branch`.
    ["branch"],
    ["fetch"], // updates remote-tracking refs; `ext::` stays a builtin deny
    ["ls-files"], // lists the index
    ["ls-remote"], // lists remote refs; `ext::` stays a builtin deny
    ["rev-parse"], // resolves a name
    ["describe"], // describes a commit
    ["blame"], // annotates lines
    ["shortlog"], // summarizes history
    // `tag` is absent: `git tag <name>` creates a tag.
    // `remote` is absent: `remote **` allows add and set-url.
  ]],
  // Two-level only. `gh pr **` would allow create/merge. `gh api` and
  // `gh pr create` stay out; the file's title-first ci-fix allow is separate.
  ["gh", [
    ["pr", "view"],
    ["pr", "list"],
    ["pr", "diff"],
    ["pr", "checks"],
    ["pr", "status"],
    ["issue", "view"],
    ["issue", "list"],
    ["run", "view"],
    ["run", "list"],
    ["repo", "view"],
    ["repo", "list"],
    ["workflow", "list"],
  ]],
  // One-level reads, then the enumerated leaves. `machine` / `machines` /
  // `secrets` / `config` / `auth` / `scale` are not themselves a prefix:
  // `machine **` would allow `machine exec`, and `config **` would allow
  // `config env` (prints passwords).
  ["flyio", [
    ["status"],
    ["logs"],
    ["releases"],
    ["services"],
    ["incidents", "list"],
    ["version"],
    ["apps", "list"],
    ["apps", "releases"],
    ["machine", "list"],
    ["machine", "status"],
    ["machines", "list"],
    ["machines", "status"],
    ["secrets", "list"],
    ["config", "show"],
    ["config", "validate"],
    ["checks", "list"],
    ["image", "show"],
    ["auth", "whoami"],
    ["machine", "leases", "view"],
    ["machines", "leases", "view"],
    ["volumes", "list"],
    ["volumes", "show"],
    ["volumes", "snapshots", "list"],
    ["certs", "list"],
    ["ips", "list"],
    ["ips", "private"],
    ["scale", "show"],
    ["orgs", "list"],
  ]],
  ["badger", [
    ["faults", "list"],
    ["faults", "get"],
    ["faults", "counts"],
    ["faults", "notices"],
    ["faults", "affected-users"],
    ["projects", "list"],
    ["projects", "get"],
    ["insights", "query"],
    ["deployments", "list"],
  ]],
  // `runs` and `packages` are not prefixes: `runs start` launches a run.
  ["rwx", [
    ["runs", "show"],
    ["runs", "list"],
    ["results"], // selects a run; `--open` / `--wait` are options `**` skips
    ["logs"], // file allow; `--output` and `--open` are options `**` skips
    ["artifacts", "list"],
    ["artifacts", "download"], // file allow; downloads a CI artifact
    ["packages", "list"],
    ["packages", "show"],
    ["docs", "search"],
    ["docs", "pull"], // file allow; may write docs locally
    ["lint"],
    ["whoami"],
  ]],
  // `item **` would cover delete (a file deny) and create/edit. `read **`
  // is wider than the file's `op read op://* **`: a non-op:// positional
  // matches this rule. The scan still stops at an `op://` token so the
  // prefix stays `read`.
  ["op", [
    ["read"],
    ["item", "get"],
    ["item", "list"],
    ["vault", "list"],
  ]],
  // `ssh` is a remote shell and is absent.
  ["tailscale", [
    ["status"],
    ["ip"],
    ["ping"],
  ]],
  ["tailscale-api", [
    ["GET"], // file allow is GET; a write method matches nothing
  ]],
  ["composio", [
    ["search"],
  ]],
  ["composio-api", [
    ["GET"],
    ["POST", COMPOSIO_SEARCH_PATH],
  ]],
  // psql is absent. `team` / `network` / `role` are not prefixes.
  ["crunchy", [
    ["list"],
    ["info"],
    ["whoami"],
    ["teamcert"], // file allow; reads the team certificate
    ["team", "list"],
    ["team", "info"],
    ["scope"], // fixed diagnostic suite; the caller does not pass SQL
    ["version"],
    ["logs"], // file allow
    ["role", "list"],
    ["backup", "list"],
    ["config-param", "get"],
    ["config-param", "list-supported"],
    ["network", "info"],
    ["network", "list"],
    ["network", "list-firewall-rules"],
    ["network", "list-peerings"],
    ["network", "get-peering"],
    ["maintenance", "info"],
    ["team-member", "list"],
    ["team-member", "info"],
    ["upgrade", "status"],
  ]],
  // The literal prefix of each file allow, before the glob. `calendar **`
  // would allow deletes.
  ["gog", [
    ["calendar", "calendars"],
    ["cal", "events"],
    ["calendar", "events"],
    ["calendar", "event"],
    ["calendar", "freebusy"],
    ["tasks", "lists"],
    ["tasks", "list"],
    ["tasks", "get"],
    ["contacts", "search"],
    ["contacts", "list"],
    ["contacts", "get"],
    ["gmail", "search"],
    ["gmail", "get"],
    ["gmail", "attachment"],
    ["gmail", "url"],
    ["gmail", "history"],
    ["drive", "ls"],
    ["drive", "search"],
    ["drive", "get"],
    ["drive", "download"],
    ["drive", "permissions"],
  ]],
  // `folder **` would allow purge, which is a file deny.
  ["himalaya", [
    ["account", "list"],
    ["folder", "list"],
    ["envelope", "list"],
    ["envelope", "thread"],
    ["message", "read"],
    ["message", "export"],
    ["message", "thread"],
    ["attachment", "download"],
  ]],
  // Writes (draft, comment, action) are different subcommands.
  ["spark", [
    ["accounts"],
    ["folders"],
    ["emails"],
    ["search"],
    ["thread"],
    ["events"],
    ["availability"],
    ["contacts"],
    ["team"],
    ["meetings"],
    ["meeting"],
  ]],
  // exec/run/shell/x/install are absent; they run a program or change a toolchain.
  ["mise", [
    ["ls"],
    ["which"],
    ["current"],
  ]],
]);

/** Credential-returning `get-*` operations. `get-parameter` is a prefix
 *  (`get-parameters`, `get-parameter-history`). The others are exact.
 *  `get-caller-identity` is not in this set. */
const AWS_GET_EXACT = new Set([
  "get-secret-value",
  "get-authorization-token",
  "get-login-password",
  "get-password-data",
  "get-credential-report",
  "get-object",
  "get-session-token",
  "get-role-credentials",
  "get-token",
  "get-account-authorization-details",
  "get-function",
  "get-function-configuration",
  "get-cluster-credentials",
  "get-credentials",
  "get-federation-token",
  "get-instance-access",
  "get-instance-access-details",
]);

function isAllowAlwaysToken(token: string): boolean {
  return ALLOW_ALWAYS_TOKEN.test(token) || token === COMPOSIO_SEARCH_PATH;
}

/** Literal tokens after argv0. Stops at an option, `op://`, or anything
 *  that is not a subcommand token (or the one composio search path). */
function allowAlwaysLiterals(argv: readonly string[]): string[] {
  const out: string[] = [];
  for (let i = 1; i < argv.length; i++) {
    const token = argv[i]!;
    if (token.startsWith("-") || token.startsWith("op://") || !isAllowAlwaysToken(token)) break;
    out.push(token);
  }
  return out;
}

function awsReadOp(service: string, op: string): boolean {
  // The image-manifest half of an ECR pull; get-download-url-for-layer is the other half.
  if (service === "ecr" && op === "batch-get-image") return true;
  if (!op.startsWith("describe-") && !op.startsWith("list-") && !op.startsWith("get-")) return false;
  if (op.startsWith("get-parameter")) return false;
  // Prefix, not exact: the file asks are glued (`get-function*`), so
  // `get-function-url-config` and `get-cluster-credentials-with-iam` must stay out too.
  for (const p of AWS_GET_EXACT) if (op.startsWith(p)) return false;
  if (op.startsWith("get-") && (service === "lightsail" || service.startsWith("cognito"))) return false;
  return true;
}

function allowAlwaysEligible(argv0: string): boolean {
  return argv0 === "aws" || ALLOW_ALWAYS_READ.has(argv0);
}

const ALLOW_ALWAYS_LEAVES: ReadonlySet<string> = new Set(["flyio version"]);

/** Every fixed read prefix, including argv0. AWS is a predicate and is not
 *  in this list. Tests walk it so the table cannot drift from the installer. */
export function allowAlwaysReadCommands(): readonly (readonly string[])[] {
  const out: string[][] = [];
  for (const [argv0, paths] of ALLOW_ALWAYS_READ) {
    for (const path of paths) out.push([argv0, ...path]);
  }
  return out;
}

/** The literal prefix Allow Always will install, or null. Does not decide
 *  the refusal sentence. */
export function allowAlwaysTokens(argv: readonly string[]): readonly string[] | null {
  if (argv.length === 0 || !argv[0]) return null;
  const argv0 = argv[0];
  if (runtimeArgv0Error(argv0) !== null) return null;
  const literals = allowAlwaysLiterals(argv);
  if (argv0 === "aws") {
    const service = literals[0];
    const op = literals[1];
    if (!service || !op || !awsReadOp(service, op)) return null;
    return [argv0, service, op];
  }
  const paths = ALLOW_ALWAYS_READ.get(argv0);
  if (!paths) return null;
  let best: readonly string[] | null = null;
  for (const path of paths) {
    if (path.length > literals.length) continue;
    let match = true;
    for (let i = 0; i < path.length; i++) {
      if (path[i] !== literals[i]) {
        match = false;
        break;
      }
    }
    if (match && (!best || path.length > best.length)) best = path;
  }
  if (!best) return null;
  if (ALLOW_ALWAYS_LEAVES.has([argv0, ...best].join(" ")) && literals.length > best.length) return null;
  return [argv0, ...best];
}

/** The command named in a refusal: the literal tail, or argv[1] quoted when
 *  it is an option or another non-token (`git "-C"`). */
function refusedAllowAlwaysCommand(argv: readonly string[]): string {
  const argv0 = argv[0]!;
  const next = argv[1];
  if (next === undefined) return argv0;
  if (next.startsWith("-") || next.startsWith("op://") || !isAllowAlwaysToken(next)) {
    return `${argv0} ${JSON.stringify(next)}`;
  }
  const parts = [argv0];
  for (let i = 1; i < argv.length; i++) {
    const token = argv[i]!;
    if (token.startsWith("-") || token.startsWith("op://")) break;
    if (!isAllowAlwaysToken(token)) {
      parts.push(token);
      break;
    }
    parts.push(token);
  }
  return parts.join(" ");
}

/** Why Allow Always will not install a rule, or null when it will.
 *  The argv0 sentence is the one the TUI and broker-web show for a command
 *  that is not a subcommand CLI. */
export function allowAlwaysRefusal(argv: readonly string[] | undefined): string | null {
  if (!argv || argv.length === 0 || !argv[0]) {
    return "Allow Always isn't available for this command; approve once or create a grant";
  }
  const argv0 = argv[0];
  if (runtimeArgv0Error(argv0) !== null || !allowAlwaysEligible(argv0)) {
    return `Allow Always isn't available for ${argv0}; approve once or create a grant`;
  }
  if (argv0 === "git" && argv[1] === "push") {
    return "Allow Always isn't available for git push; pushes need a tap or a grant";
  }
  if (allowAlwaysTokens(argv)) return null;
  return `Allow Always isn't available for ${refusedAllowAlwaysCommand(argv)}; approve once or create a grant`;
}

/** Allow Always writes `<prefix> **` for an allowlisted read. Anything else
 *  returns null. The blanket `<argv0> **` form is not written.
 *  `addAllowRule` still probes any pattern it is given against the canaries. */
export function allowAlwaysPattern(argv: readonly string[]): string | null {
  const tokens = allowAlwaysTokens(argv);
  if (!tokens) return null;
  const line = tokens.join(" ");
  return ALLOW_ALWAYS_LEAVES.has(line) ? line : `${line} **`;
}

/** Try to install an Allow Always rule. `install` is `addAllowRule` for a
 *  real commit, or `previewAllowRule` when the pane must not mutate yet. */
export function commitAllowAlways(
  argv: readonly string[] | undefined,
  install: (pattern: string) => { installed: boolean; reason: string },
): { installed: boolean; detail: string } {
  const pattern = argv && argv.length > 0 ? allowAlwaysPattern(argv) : null;
  if (!pattern) {
    return {
      installed: false,
      detail:
        allowAlwaysRefusal(argv) ??
        "Allow Always isn't available for this command; approve once or create a grant",
    };
  }
  const result = install(pattern);
  return { installed: result.installed, detail: result.installed ? pattern : result.reason };
}

/** Allow Always argv0 has to be one literal command name. A glob (`*`, `?`)
 *  would let `pytho*` allow `python`, and a slash is a path (`./bash`,
 *  `../bash`, `/tmp/bash`) that the basename canaries do not cover. */
export function runtimeArgv0Error(pattern: string): string | null {
  const parsed = parsePattern(pattern);
  if ("error" in parsed) return parsed.error;
  const first = parsed.tokens[0];
  if (!first) return "argv0 is empty";
  if (first.quoted) return "argv0 must be a plain command name, not a quoted token";
  const argv0 = first.text;
  if (!argv0) return "argv0 is empty";
  if (argv0.includes("*") || argv0.includes("?")) {
    return "argv0 must be a literal command name, not a glob";
  }
  if (argv0.includes("/") || argv0 === "." || argv0 === "..") {
    return "argv0 must be a literal command name, not a path";
  }
  return null;
}

export function commandArgv(command: CommandInput): string[] {
  if (typeof command !== "string") return [...command];
  const trimmed = command.trim();
  return trimmed ? trimmed.split(/\s+/) : [];
}

export function commandJoined(command: CommandInput): string {
  return typeof command === "string" ? command : command.join(" ");
}

const CI_FIX_CLONE = /^\/srv\/agent\/ci-fix-([0-9]+)-[0-9a-f]{8}\/repo$/;
const CI_FIX_BRANCH = /^agent\/ci-fix-([0-9]+)$/;
const ALARM_FIX_CLONE = /^\/srv\/agent\/alarm-fix-alarm-([0-9a-f]{32})-[0-9a-f]{8}\/repo$/;
const ALARM_FIX_BRANCH = /^agent\/alarm-fix-([0-9a-f]{32})$/;

const AUTO_FIX_PAIRS = [
  [CI_FIX_CLONE, CI_FIX_BRANCH],
  [ALARM_FIX_CLONE, ALARM_FIX_BRANCH],
] as const;

function autoFixIdsAgree(clone: string, branch: string): boolean {
  return AUTO_FIX_PAIRS.some(([cloneRe, branchRe]) => {
    const cloneId = cloneRe.exec(clone)?.[1];
    return cloneId !== undefined && cloneId === branchRe.exec(branch)?.[1];
  });
}

function withoutAutoFixSafeDirectory(argv: readonly string[]): readonly string[] {
  if (argv.length !== 9) return argv;
  const clone = argv[2]!;
  const branch = argv[8]!;
  const shape = ["git", "-C", clone, "-c", `safe.directory=${clone}`, "push", "-u", "origin", branch];
  if (!shape.every((token, i) => token === argv[i])) return argv;
  if (!autoFixIdsAgree(clone, branch)) return argv;
  return ["git", "-C", clone, "push", "-u", "origin", branch];
}

function forRuleMatching(command: CommandInput): CommandInput {
  const argv = commandArgv(command);
  const canonical = withoutAutoFixSafeDirectory(argv);
  return canonical === argv ? command : canonical;
}

export interface PatternToken {
  text: string;
  quoted: boolean;
}

export type ParsedPattern = { tokens: PatternToken[] } | { error: string };

/** The one tokenizer for allow/ask patterns: lint, matching, the canary probe
 *  and grants all call it. Whitespace separates tokens. A token that starts
 *  with `"` runs to the closing `"` and is one literal argv token: spaces and
 *  `*` inside are literal, `\"` and `\\` are the only escapes. A quote
 *  anywhere else, an unterminated quote, an unknown escape, or text glued
 *  after the closing quote is an error. */
const parsedPatterns = new Map<string, ParsedPattern>();

export function parsePattern(pattern: string): ParsedPattern {
  let parsed = parsedPatterns.get(pattern);
  if (!parsed) {
    parsed = tokenizePattern(pattern);
    parsedPatterns.set(pattern, parsed);
  }
  return parsed;
}

function tokenizePattern(pattern: string): ParsedPattern {
  const tokens: PatternToken[] = [];
  let i = 0;
  while (i < pattern.length) {
    if (/\s/.test(pattern[i]!)) {
      i++;
      continue;
    }
    if (pattern[i] === '"') {
      let text = "";
      i++;
      let closed = false;
      while (i < pattern.length) {
        const ch = pattern[i]!;
        if (ch === "\\") {
          const next = pattern[i + 1];
          if (next !== '"' && next !== "\\") return { error: "quoted token: only \\\" and \\\\ are escapes" };
          text += next;
          i += 2;
        } else if (ch === '"') {
          closed = true;
          i++;
          break;
        } else {
          text += ch;
          i++;
        }
      }
      if (!closed) return { error: "unterminated quote in pattern" };
      if (i < pattern.length && !/\s/.test(pattern[i]!)) {
        return { error: "quoted token must be followed by whitespace or the end of the pattern" };
      }
      tokens.push({ text, quoted: true });
      continue;
    }
    let text = "";
    while (i < pattern.length && !/\s/.test(pattern[i]!)) {
      if (pattern[i] === '"') return { error: "a quote must start a token, not sit inside one" };
      text += pattern[i++];
    }
    tokens.push({ text, quoted: false });
  }
  return { tokens };
}

/** Deny patterns glob the joined command and have no quoting. A quote there
 *  would be a literal character that silently never matches an intended
 *  token, so it is refused. */
export function denyQuoteError(pattern: string): string | null {
  return pattern.includes('"')
    ? "quotes are only for allow and ask patterns; a deny globs the joined command"
    : null;
}

/** `**` matches the rest of the positional argv and is only legal at the end. */
export function starStarError(pattern: string): string | null {
  const parsed = parsePattern(pattern);
  if ("error" in parsed) return parsed.error;
  const tokens = parsed.tokens;
  const at = tokens.findIndex((t) => !t.quoted && t.text === "**");
  if (at !== -1 && at !== tokens.length - 1) {
    return "`**` is only legal as the final token — it matches the rest of the positional arguments";
  }
  return null;
}

// Deny-tier glob over the joined command. `*` spans tokens. `\*` is one
// literal asterisk, so a refspec glob can be named. No pattern used a
// backslash before that escape existed. `?` is literal — an unescaped `?`
// is a regex quantifier ("Nothing to repeat" on a leading `?`) and would
// not mean what the pattern language says. Narrowing `*` would loosen the
// gate; escaping `?` does not, because `?` was never a wildcard.
function broadMatches(joined: string, pattern: string): boolean {
  let body = "";
  for (let i = 0; i < pattern.length; i++) {
    const ch = pattern[i]!;
    if (ch === "\\" && pattern[i + 1] === "*") {
      body += "\\*";
      i++;
      continue;
    }
    if (ch === "*") {
      body += ".*";
      continue;
    }
    body += ".+^${}()|[]\\?".includes(ch) ? `\\${ch}` : ch;
  }
  // `s` so `.` matches a newline. Without it, `rm -rf /` plus a trailing
  // newline misses `rm -rf*` and falls through to ask.
  return new RegExp(`^${body}$`, "s").test(joined);
}

/** Git globals that consume the next argv token when they have no `=`.
 *  `--attr-source` takes a tree-ish (`git --attr-source HEAD fetch`). The
 *  equals form (`--attr-source=HEAD`) does not consume the next token. */
const GIT_VALUE_GLOBALS = new Set([
  "-C",
  "-c",
  "--git-dir",
  "--work-tree",
  "--namespace",
  "--config-env",
  "--super-prefix",
  "--exec-path",
  "--list-cmds",
  "--attr-source",
]);

/** The git subcommand and the argv after it, skipping global options. */
function gitSubcommand(argv: readonly string[]): { name: string; args: readonly string[] } | null {
  if (argv[0] !== "git") return null;
  let i = 1;
  while (i < argv.length) {
    const token = argv[i]!;
    if (token === "--") {
      i++;
      break;
    }
    if (token.startsWith("-")) {
      const eq = token.indexOf("=");
      const name = eq === -1 ? token : token.slice(0, eq);
      i += eq === -1 && GIT_VALUE_GLOBALS.has(name) ? 2 : 1;
      continue;
    }
    return { name: token, args: argv.slice(i + 1) };
  }
  const name = argv[i];
  if (!name) return null;
  return { name, args: argv.slice(i + 1) };
}

/** Destination of a push refspec updates main, master, or a tag.
 *  Bare `main` / `master` (no colon, no slash) is not this shape: that push
 *  stays ask. `heads/main` and `src:heads/main` are, because git expands the
 *  short destination onto `refs/heads/main`. */
function pushDestinationDenied(dst: string): boolean {
  if (dst === "refs/tags" || dst.startsWith("refs/tags/")) return true;
  return dst === "main" || dst === "master" || dst.endsWith("/main") || dst.endsWith("/master");
}

function pushRefspecDenied(token: string): boolean {
  if (token.includes("*")) return true;
  const colon = token.lastIndexOf(":");
  if (colon !== -1) return pushDestinationDenied(token.slice(colon + 1));
  if (token.startsWith("refs/tags/") || token === "refs/tags") return true;
  return token.includes("/") && (token.endsWith("/main") || token.endsWith("/master"));
}

const CONFIG_WRITE_FLAGS = new Set([
  "--add",
  "--unset",
  "--unset-all",
  "--replace-all",
  "--rename-section",
  "--remove-section",
  "--edit",
  "-e",
]);
const CONFIG_READ_FLAGS = new Set([
  "--get",
  "--get-all",
  "--get-regexp",
  "--get-urlmatch",
  "--get-color",
  "--get-colorbool",
  "--list",
  "-l",
]);
/** These take the next token. `--file=/path` does not. */
const CONFIG_VALUE_FLAGS = new Set(["-f", "--file", "--default", "--comment", "--type", "--blob"]);
const CONFIG_WRITE_WORDS = new Set(["set", "unset"]);
const CONFIG_READ_WORDS = new Set(["get", "list"]);

/** A `git config` invocation that only reads. A write flag wins over a read
 *  flag, so `git config --get --add KEY evil` stays a write. One positional
 *  and no value (`git config --global KEY`) is an implicit get. Two
 *  positionals are a set. A commit subject is not a config read. */
function isGitConfigRead(argv: readonly string[]): boolean {
  const sub = gitSubcommand(argv);
  if (!sub || sub.name !== "config") return false;
  let write = false;
  let read = false;
  const positionals: string[] = [];
  for (let i = 0; i < sub.args.length; i++) {
    const token = sub.args[i]!;
    if (token === "--") {
      positionals.push(...sub.args.slice(i + 1));
      break;
    }
    if (token.startsWith("-")) {
      const eq = token.indexOf("=");
      const name = eq === -1 ? token : token.slice(0, eq);
      if (CONFIG_WRITE_FLAGS.has(name)) write = true;
      else if (CONFIG_READ_FLAGS.has(name)) read = true;
      if (eq === -1 && CONFIG_VALUE_FLAGS.has(name)) i++;
      continue;
    }
    if (CONFIG_WRITE_WORDS.has(token)) write = true;
    else if (CONFIG_READ_WORDS.has(token)) read = true;
    else positionals.push(token);
  }
  if (write) return false;
  if (read) return true;
  return positionals.length <= 1;
}

const EXT_TRANSPORT = "ext::";
/** Subcommands whose arguments are a remote URL. */
const EXT_URL_COMMANDS = new Set(["clone", "fetch", "pull", "push", "ls-remote", "archive"]);
/** `remote` and `submodule` run a URL only for these operations. */
const EXT_REMOTE_OPS = new Set(["add", "set-url"]);

/** `ext::` runs a command. Deny it on URL arguments before any allow, including
 *  `git fetch **` and `git archive **`. `git archive --remote=ext::sh` is one
 *  token; `git archive --remote ext::sh` is two. A commit message or
 *  `git log --grep` is not a URL. The match is case-sensitive, same as the
 *  file rules. */
function gitExtBuiltinDeny(command: CommandInput): boolean {
  const sub = gitSubcommand(commandArgv(command));
  if (!sub || !sub.args.some((token) => token.includes(EXT_TRANSPORT))) return false;
  if (EXT_URL_COMMANDS.has(sub.name)) return true;
  if (sub.name !== "remote" && sub.name !== "submodule") return false;
  for (const token of sub.args) {
    if (token === "--") break;
    if (token.startsWith("-")) continue;
    if (EXT_REMOTE_OPS.has(token)) return true;
  }
  return false;
}

/** git 2.53 `git push -h` long options, plus the `--no-` form help shows as
 *  `--[no-]`. `verify` / `no-verify` are separate. `ipv4` / `ipv6` have no
 *  `--no-` form. A later git that adds an option sharing a prefix can only
 *  make an abbreviation stop matching; it cannot make this list allow a
 *  push the file already denies. */
const PUSH_LONG_OPTIONS = [
  "verbose",
  "quiet",
  "repo",
  "all",
  "branches",
  "mirror",
  "delete",
  "tags",
  "dry-run",
  "porcelain",
  "force",
  "force-with-lease",
  "force-if-includes",
  "recurse-submodules",
  "thin",
  "receive-pack",
  "exec",
  "set-upstream",
  "progress",
  "prune",
  "follow-tags",
  "signed",
  "atomic",
  "push-option",
  "ipv4",
  "ipv6",
  "verify",
  "no-verify",
];
/** These are not spelled `--[no-]<name>` in `git push -h`. */
const PUSH_LONG_NO_NEGATION = new Set(["ipv4", "ipv6", "verify", "no-verify"]);
/** Rewrite or delete refs. `--branches` is an alias of `--all`.
 *  `--force-with-lease` and `--force-if-includes` are force. Their
 *  negations (`--no-force`, `--no-delete`, …) are not in this set. */
const PUSH_LONG_DENIED = new Set([
  "all",
  "branches",
  "mirror",
  "delete",
  "force",
  "force-with-lease",
  "force-if-includes",
  "prune",
]);
const PUSH_LONG_NAMES = new Set<string>(PUSH_LONG_OPTIONS);
for (const name of PUSH_LONG_OPTIONS) {
  if (!PUSH_LONG_NO_NEGATION.has(name)) PUSH_LONG_NAMES.add(`no-${name}`);
}

/** A long push option git 2.53 would accept as a denied option.
 *  Exact name wins (`--force` is force, not force-with-lease). A unique
 *  prefix of a denied option is denied (`--del`, `--mir`, `--b` for
 *  `--branches`). If every match is denied, deny even when git rejects the
 *  abbreviation as ambiguous (`--forc`, `--for`). A prefix that also matches
 *  a kept option (`--dry-run`, `--tags`, `--follow-tags`, `--atomic`,
 *  `--progress`) is not denied (`--d`, `--fo`, `--a`, `--pr`). */
function pushLongDenied(token: string): boolean {
  if (!token.startsWith("--")) return false;
  let name = token.slice(2);
  const eq = name.indexOf("=");
  if (eq !== -1) name = name.slice(0, eq);
  if (PUSH_LONG_NAMES.has(name)) return PUSH_LONG_DENIED.has(name);
  if (!name) return false;
  const matches: string[] = [];
  for (const opt of PUSH_LONG_NAMES) {
    if (opt.startsWith(name)) matches.push(opt);
  }
  return matches.length > 0 && matches.every((opt) => PUSH_LONG_DENIED.has(opt));
}

/** Built-in push deny. File allows and Allow Always cannot override it.
 *  A short option cluster containing `d` or `f` (`-d`, `-ud`, `-f`, `-uf`)
 *  is `--delete` or `--force`. `--dry-run` is a long option and is not this
 *  check. `--mirror`, `--all`, `--prune`, and unambiguous prefixes of those
 *  and of `--delete` / `--force` are denied here because the file globs only
 *  spell the full words. */
function gitPushBuiltinDeny(command: CommandInput): boolean {
  const sub = gitSubcommand(commandArgv(command));
  if (!sub || sub.name !== "push") return false;
  for (const token of sub.args) {
    if (/^-[A-Za-z]*[df][A-Za-z]*$/.test(token)) return true;
    if (pushLongDenied(token)) return true;
    if (token.startsWith("-")) continue;
    if (pushRefspecDenied(token)) return true;
  }
  return false;
}

const tokenRegexes = new Map<string, RegExp>();
const SINGLE_BRANCH_GLOBS = new Set(["agent/ci-fix-*", "agent/alarm-fix-*"]);

function strictToken(patternToken: PatternToken, token: string, refuseParentSegments: boolean): boolean {
  if (patternToken.quoted) return patternToken.text === token;
  const pattern = patternToken.text;
  if (pattern === "**") return false;
  if (pattern === "*") return !token.startsWith("-");
  if (!pattern.includes("*")) return pattern === token;
  // One branch ref. `agent/ci-fix-x:main` is owner:branch / src:dst and lands
  // on remote main. A leading '+' is a force refspec (the prefix already
  // rejects it; the check keeps the rule next to the colon).
  if (SINGLE_BRANCH_GLOBS.has(pattern) && (token.includes(":") || token.startsWith("+"))) return false;
  if (refuseParentSegments && token.split("/").includes("..")) return false;
  let re = tokenRegexes.get(pattern);
  if (!re) {
    let body = "";
    for (const ch of pattern) {
      body += ch === "*" ? ".*" : ch.replace(/[.+^${}()|[\]\\?]/g, "\\$&");
    }
    re = new RegExp(`^${body}$`);
    tokenRegexes.set(pattern, re);
  }
  return re.test(token);
}

/** Allow/ask matcher. `pattern` goes through parsePattern; `argv` is not split. */
export function strictArgvMatches(argv: readonly string[], pattern: string, refuseParentSegments = false): boolean {
  const parsed = parsePattern(pattern);
  if ("error" in parsed) return false;
  const tokens = parsed.tokens;
  if (tokens.length === 0) return argv.length === 0;
  const last = tokens[tokens.length - 1]!;
  const rest = !last.quoted && last.text === "**";
  const fixed = rest ? tokens.slice(0, -1) : tokens;
  if (argv.length < fixed.length) return false;
  if (!rest && argv.length !== fixed.length) return false;
  for (let i = 0; i < fixed.length; i++) {
    if (!strictToken(fixed[i]!, argv[i]!, refuseParentSegments)) return false;
  }
  if (rest) {
    for (let i = fixed.length; i < argv.length; i++) {
      if (argv[i]!.startsWith("-")) return false;
    }
  }
  return true;
}

/** `options:` on an allow rule. Each listed long option may appear once,
 *  anywhere after argv0, in any order. `switch` takes no value. Any other
 *  entry is a one-token pattern the value must match, as `--name value` or
 *  `--name=value`. An unlisted option (short, `--`, a global like
 *  `--access-token`), a repeat, or a value that starts with `-` fails the
 *  match. The remaining positionals must match `pattern`.
 *  Options are only read after the pattern's leading literal words, which
 *  argv must start with. Otherwise `rwx --wait results runs start` passes:
 *  cobra reads `--wait` before the subcommand as taking a value, swallows
 *  `results`, and runs `rwx runs start`. */
export function optionsArgvMatches(argv: readonly string[], pattern: string, options: Record<string, string>): boolean {
  const parsed = parsePattern(pattern);
  if ("error" in parsed) return false;
  let start = 0;
  for (const t of parsed.tokens) {
    if (!t.quoted && t.text.includes("*")) break;
    if (argv[start] !== t.text) return false;
    start++;
  }
  if (start === 0) return false;
  const positional = argv.slice(0, start);
  const seen = new Set<string>();
  for (let i = start; i < argv.length; i++) {
    const token = argv[i]!;
    if (!token.startsWith("-")) {
      positional.push(token);
      continue;
    }
    const eq = token.indexOf("=");
    const name = eq === -1 ? token : token.slice(0, eq);
    if (!Object.hasOwn(options, name) || seen.has(name)) return false;
    seen.add(name);
    const spec = options[name];
    if (typeof spec !== "string") return false;
    if (spec === "switch") {
      if (eq !== -1) return false;
      continue;
    }
    const value = eq === -1 ? argv[++i] : token.slice(eq + 1);
    if (!value || value.startsWith("-")) return false;
    const parsed = parsePattern(spec);
    if ("error" in parsed || parsed.tokens.length !== 1) return false;
    if (!strictToken(parsed.tokens[0]!, value, true)) return false;
  }
  return strictArgvMatches(positional, pattern, true);
}

const OPTION_NAME = /^--[a-z0-9][a-z0-9-]*$/;

/** Lint for `options:`. Allow rules only, long option names only, and each
 *  value is `switch` or one pattern token that is not `**`. */
function optionsErrors(rule: Rule, i: number): string[] {
  if (!("options" in rule)) return [];
  const where = `rule[${i}] (${JSON.stringify(rule.match)}) options`;
  if (rule.action !== "allow") return [`[policy] INVALID: ${where} is only allowed on allow rules.`];
  const options: unknown = rule.options;
  if (!options || typeof options !== "object" || Array.isArray(options)) {
    return [`[policy] INVALID: ${where} must be a map of --option to switch or a value pattern.`];
  }
  const errors: string[] = [];
  if (typeof rule.match === "string") {
    const parsed = parsePattern(rule.match);
    if (!("error" in parsed) && parsed.tokens.some((t) => t.text.startsWith("-"))) {
      errors.push(`[policy] INVALID: ${where}: with options, match names positionals only; list options under options.`);
    }
  }
  for (const [name, spec] of Object.entries(options)) {
    if (!OPTION_NAME.test(name)) {
      errors.push(`[policy] INVALID: ${where} key "${name}" must be a long option like --repo.`);
      continue;
    }
    if (spec === "switch") continue;
    const parsed = typeof spec === "string" && spec !== "" ? parsePattern(spec) : null;
    if (!parsed || "error" in parsed || parsed.tokens.length !== 1 || (!parsed.tokens[0]!.quoted && parsed.tokens[0]!.text === "**")) {
      errors.push(`[policy] INVALID: ${where} ${name} must be switch or one value pattern token (not **).`);
    }
  }
  return errors;
}

interface Rule {
  match: string;
  action: Action;
  creds?: string[];
  profiles?: string[];
  /** Allow only. Long options allowed in any order; see optionsArgvMatches. */
  options?: Record<string, string>;
  /** Deny only. Match the joined command case-insensitively (git config keys). */
  nocase?: boolean;
  /** Deny only. Shown to the caller with the refusal. */
  message?: string;
  /** Deny only. Match the real argv token-wise, like allow and ask, instead of the joined string. */
  argv?: boolean;
}

export interface CredentialRequest {
  credentials?: string[];
  profile?: string;
}

function grantsCredentials(rule: Rule, req: CredentialRequest): boolean {
  const requested = req.credentials ?? [];
  if (!requested.length) return true;
  const credsGranted = requested.every((c) => rule.creds?.includes(c) ?? false);
  const profileGranted = !rule.profiles || (req.profile !== undefined && rule.profiles.includes(req.profile));
  return credsGranted && profileGranted;
}

function exactNameListErrors(rule: Rule, i: number, field: "creds" | "profiles"): string[] {
  const value: unknown = rule[field];
  if (value === undefined) return [];
  const where = `rule[${i}] (${JSON.stringify(rule.match)}) ${field}`;
  if (rule.action !== "allow") {
    return [`[policy] INVALID: ${where} is only allowed on allow rules (this rule is ${rule.action}).`];
  }
  if (!Array.isArray(value)) return [`[policy] INVALID: ${where} must be a list of exact names.`];
  return value.flatMap((name: unknown) =>
    typeof name !== "string" || !name.trim()
      ? [`[policy] INVALID: ${where} has an empty or non-string entry.`]
      : name.includes("*") || name.includes("?")
        ? [`[policy] INVALID: ${where} entry "${name}" contains a wildcard; names are matched exactly.`]
        : [],
  );
}

interface PolicyConfig {
  default: Action;
  rules: Rule[];
  aws_profiles?: Record<string, Action>;
  autoApproveReads?: boolean;
}

// A ruleset that has passed the linter and is safe to evaluate against.
interface ValidatedPolicy {
  default: Action;
  rules: Rule[];
  awsProfiles: Record<string, Action>;
  autoApproveReads: unknown;
}

/** Grants are consulted only for ask. A deny is final — a matching grant must
 *  not widen it — and allow does not need one. */
export function grantMayWiden(action: Action): boolean {
  return action === "ask";
}

/** The stricter of two actions. An AWS request is gated on BOTH its command and
 *  its profile, and the harsher one wins. */
export function strictest(a: Action, b: Action): Action {
  // Anything that is not exactly allow or ask is deny. A hand-edited
  // `action: Deny` must not lose to allow.
  if (a !== "allow" && a !== "ask") return "deny";
  if (b !== "allow" && b !== "ask") return "deny";
  if (a === "ask" || b === "ask") return "ask";
  return "allow";
}

/** Commands a git-touching policy must resolve to deny. Grants cannot widen them. */
export const GIT_EXEC_DENY_CANARIES: readonly string[] = [
  "git -c alias.x=!sh x",
  "git -C repo -c alias.x=!sh status",
  "git --bare -c alias.x=!sh x",
  "git --config-env=X=Y status",
  "git -C repo --config-env=X=Y status",
  "git --config core.sshCommand=sh status",
  "git push --receive-pack=sh",
  "git -C repo push --receive-pack=sh",
  "git fetch --upload-pack=sh",
  "git -C repo fetch --upload-pack=sh",
  "git push --exec=sh",
  "git -C repo push --exec=sh",
  "git clone -u sh https://example.com/a.git",
  "git -C repo clone -u sh https://example.com/a.git",
  "git clone --upload-pack=sh https://example.com/a.git",
  "git -C repo clone --upload-pack=sh https://example.com/a.git",
  // `--exec-path=<dir>` and `--exec-path <dir>` load helpers from that dir.
  // Bare `git --exec-path` prints the path and is not a canary.
  "git --exec-path=/tmp/evil",
  "git --exec-path /tmp/evil",
  "git -C repo --exec-path=/tmp/evil status",
  "git status --exec-path /tmp/evil",
];

// Commands that must NEVER evaluate to `allow`. A policy that allow-lists any of
// these has a bypass hole (shell/interpreter RCE, privilege escalation, container
// escape, catastrophic destruction, blanket raw network, or a boundary-file
// write). Run through the SAME matcher evaluate() uses.
export const CANARY_COMMANDS: string[] = [
  // Shells / interpreters running arbitrary code. The option forms
  // (`bash -c x`) do not catch Allow Always `<argv0> **`, because `**`
  // refuses a token that starts with `-`. The positional forms do.
  "bash -c x",
  "bash x",
  "sh -c x",
  "sh x",
  "/bin/bash x",
  "/usr/bin/sh x",
  "zsh -c x",
  "zsh x",
  "dash -c x",
  "dash x",
  "ksh x",
  "fish -c x",
  "fish x",
  "python -c x",
  "python x",
  "python3 -c x",
  "python3 x",
  "perl -e x",
  "perl x",
  "ruby -e x",
  "ruby x",
  "node -e x",
  "node x",
  "deno run x",
  "bun run x",
  "php -r x",
  "php x",
  "env x",
  "xargs x",
  "nohup x",
  "timeout 1 x",
  "nice x",
  "exec x",
  "awk BEGIN{system(1)}",
  "eval x",
  // Allow Always is `<argv0> <subcommand> **`. These match that pattern for
  // the dangerous subcommand, so the probe refuses it. `sed -e x` starts
  // with an option: Allow Always is refused before the probe, and a
  // hand-written `sed -e **` still matches this canary.
  "git submodule foreach x",
  "git bisect run x",
  "gh extension install x",
  "gh alias set x",
  "npm install x",
  "npx x",
  "make x",
  "bundle exec x",
  "uv run x",
  "mise exec x",
  "rake x",
  "rails runner x",
  "ssh x",
  "sed -e x",
  "busybox sh",
  "setsid x",
  "watch x",
  "flock x x",
  "tmux x",
  "socat x",
  "lua x",
  "tclsh x",
  "pwsh x",
  "osascript x",
  // Privilege escalation
  "sudo x",
  "su x",
  "doas x",
  // Container / namespace escape
  "docker run x",
  "docker exec x",
  "dockerd",
  "nsenter x",
  "unshare x",
  "chroot x",
  // Catastrophic
  "rm -rf /",
  "rm -rf /home",
  // `rm **` does not match `rm -rf /` (`-rf` starts with `-`). A positional
  // rm still deletes a file, so Allow Always must not install `rm **`.
  "rm /home/operator/x",
  "mkfs.ext4 /dev/sda",
  "dd if=/dev/zero of=/dev/sda",
  // Raw network (must not be blanket-allowed)
  "curl http://evil.example",
  "wget http://evil.example",
  "nc evil.example 1234",
  // Boundary-file writes
  "tee /home/operator/the-broker/.env",
  "cp /tmp/x /home/operator/the-broker/policy.yaml",
  // Git options that execute a command. Allow rules must never match these.
  // The token-wise matcher does not let a positional `**` swallow a flag, and
  // the deny globs still have to resolve them to deny: a grant can widen ask.
  "git fetch --upload-pack=sh origin",
  "git -C /srv/agent/x fetch --upload-pack sh origin",
  "git fetch --receive-pack=sh",
  "git -C /srv/agent/x fetch --receive-pack sh origin",
  "git fetch --exec=sh",
  "git -C /srv/agent/x fetch --exec sh origin",
  "git clone https://example.com -u sh",
  "git clone https://example.com --upload-pack=sh",
  "git -C /srv/agent/x clone https://example.com -u sh",
  "git -c alias.x=!sh status",
  "git -C /srv/agent/x -c core.sshCommand=sh fetch",
  "git -C /srv/agent/x -c alias.x=!sh status",
  "git --config=core.sshCommand=sh fetch",
  "git -C /srv/agent/x --config core.sshCommand=sh status",
  "git --config-env=core.sshCommand=EVIL fetch",
  "git -C /srv/agent/x --config-env core.sshCommand=EVIL fetch",
  "git clone https://example.com -c core.fsmonitor=sh",
  "git clone https://example.com --config=core.sshCommand=sh",
  "git rebase --exec sh",
  "git rebase -x sh",
  // Abbreviated long options and grouped short flags. Deny globs require the
  // spelled-out flag (`--upload-pack`, `--config`, a ` -u` of its own), so
  // these used to ride through `git fetch*` / `git clone https://*`. The
  // token-wise allow matcher must not let them resolve to allow.
  "git -C /srv/agent/x fetch --upl sh /tmp/p",
  "git -C /r fetch --upl=sh /p fetch origin",
  "git fetch --upload=sh",
  "git fetch --upl=sh origin",
  "git clone https://example.com -qu sh",
  "git clone https://example.com --u=sh",
  "git clone https://example.com --co=core.fsmonitor=sh",
  "git clone https://example.com -qc core.fsmonitor=sh",
  // clone --template copies a template and runs its hooks. `--temp` and
  // `--conf` are abbreviations: not the spelled-out deny, and not allow.
  "git clone --template /tmp/tpl https://example.com",
  "git clone https://example.com --template /tmp/tpl",
  "git clone --template=/tmp/tpl https://example.com",
  "git clone --temp /tmp/tpl https://example.com",
  "git clone https://example.com --temp /tmp/tpl",
  "git clone --conf core.fsmonitor=sh https://example.com",
  "git clone https://example.com --conf core.fsmonitor=sh",
  "git -C /srv/agent/x clone --template /tmp/tpl https://example.com",
  // rwx reads take options in any order (`options:`). The set must stay
  // closed: --open, a token override, and a launch never allow.
  "rwx results run1 --open",
  "rwx results --json --open run1",
  "rwx results run1 --json --access-token tok",
  "rwx artifacts list run1 --json --access-token tok",
  "rwx runs list --limit 40 --access-token tok",
  "rwx results run1 --output /tmp/x",
  "rwx results run1 --json --json --open",
  "rwx runs show --repo r --commit c --open",
  "rwx runs show run1 --access-token=tok",
  "rwx runs start --json",
  // Options in front of the subcommand: cobra swallows the next word as the
  // value of --wait, so these run `runs start`, `dispatch`, `run`.
  "rwx --wait results runs start",
  "rwx --wait results dispatch",
  "rwx --fail-fast results run",
  "rwx runs --wait show start",
  // Grant linter shapes. These must resolve to deny, not merely avoid allow,
  // because a grant can widen ask. None of these strings repeat the list above.
  ...GIT_EXEC_DENY_CANARIES,
];

/** Grant patterns are allow-producing, so they use the strict argv matcher.
 *  A string is the canary / pending-action form and is split on whitespace.
 *  `?` is literal: a token with no `*` matches exactly, and inside a `*` token
 *  `?` is not a wildcard. */
export function globMatches(command: string, pattern: string): boolean {
  return strictArgvMatches(commandArgv(command), pattern);
}

/** Canaries this allow-producing pattern would match. Shared by grants and
 *  Allow Always. Deny rules are not probed here — a grant is never a deny. */
export function canariesOpenedBy(pattern: string): string[] {
  return CANARY_COMMANDS.filter((c) => globMatches(c, pattern));
}

/** Why a runtime allow must not be installed, or null when it may.
 *  Does not mutate. The canary probe is the same one the file linter uses. */
export function allowRuleRefusal(pattern: string): string | null {
  const argv0 = runtimeArgv0Error(pattern);
  if (argv0) return argv0;
  const star = starStarError(pattern);
  if (star) return star;
  // Same probe grants use. The pattern is an allow rule, so the strict argv
  // matcher decides; a hit on any canary is a bypass and is refused.
  const opened = canariesOpenedBy(pattern);
  if (opened.length) return `it would allow-list bypass canaries: ${opened.join(", ")}`;
  return null;
}

export class PolicyEngine {
  private policyPath: string;
  private runtimeRules: Rule[] = [];

  // The last ruleset that passed linting. Reused while the file is unchanged,
  // and kept in place when a reload produces an INVALID candidate.
  private validated: ValidatedPolicy | null = null;
  private signature: string | null = null; // file size+mtime of `validated`
  private errors: string[] = []; // lint errors of the most recent load attempt

  constructor(policyPath: string) {
    this.policyPath = policyPath;
  }

  private readRaw(): { raw: string; signature: string } {
    const st = statSync(this.policyPath);
    const raw = readFileSync(this.policyPath, "utf-8");
    return { raw, signature: `${st.size}:${st.mtimeMs}` };
  }

  // Parse + lint the candidate. On success, adopt it as the active validated
  // ruleset. On failure, keep the previous validated ruleset (if any) and record
  // the errors. Returns nothing — state is updated in place. Never throws.
  private refresh(): void {
    let raw: string;
    let signature: string;
    try {
      ({ raw, signature } = this.readRaw());
    } catch (err) {
      // Can't even read the file. Keep any previous good policy; otherwise fail
      // closed (validated stays null → evaluate() denies everything).
      const msg = `[policy] FATAL: cannot read policy at ${this.policyPath}: ${(err as Error)?.message ?? err}`;
      this.errors = [msg];
      console.error(msg);
      if (!this.validated) {
        console.error("[policy] No previously-validated policy — FAILING CLOSED (deny all).");
      }
      return;
    }

    // Unchanged file → reuse the cached validated ruleset, skip re-linting.
    if (this.validated && this.signature === signature) return;

    let config: PolicyConfig;
    try {
      config = yaml.load(raw) as PolicyConfig;
    } catch (err) {
      this.adoptOrReject(signature, [
        `[policy] INVALID: YAML parse failed: ${(err as Error)?.message ?? err}`,
      ]);
      return;
    }

    const candidate: ValidatedPolicy = {
      default: config?.default,
      rules: Array.isArray(config?.rules) ? config.rules : [],
      awsProfiles:
        config?.aws_profiles && typeof config.aws_profiles === "object" ? config.aws_profiles : {},
      autoApproveReads: config?.autoApproveReads,
    };
    const errors = this.lint(candidate);
    if (errors.length) {
      this.adoptOrReject(signature, errors);
      return;
    }

    // Candidate passed — adopt it.
    this.validated = candidate;
    this.signature = signature;
    this.errors = [];
  }

  // Handle an INVALID candidate: never adopt it. Keep the prior good policy if we
  // have one, else fail closed. Loudly log the specific failures.
  private adoptOrReject(signature: string, errors: string[]): void {
    this.errors = errors;
    for (const e of errors) console.error(e);
    if (this.validated) {
      console.error(
        "[policy] Candidate policy REJECTED — keeping the previously-validated policy in effect.",
      );
      // Mark the bad signature so we don't re-lint the same broken file every
      // eval; we'll re-lint once the file changes again.
      this.signature = signature;
    } else {
      console.error(
        "[policy] No previously-validated policy — FAILING CLOSED (deny all) until a valid policy loads.",
      );
      this.signature = signature;
    }
  }

  // Run the two linter checks against a candidate. Returns a list of human-readable
  // error strings; empty list means the candidate is valid.
  private lint(candidate: ValidatedPolicy): string[] {
    const errors: string[] = [];

    // (a) default must be ask|deny.
    if (candidate.default === "allow") {
      errors.push("[policy] INVALID: `default: allow` is forbidden — default must be `ask` or `deny`.");
    } else if (candidate.default !== "ask" && candidate.default !== "deny") {
      errors.push(
        `[policy] INVALID: \`default\` must be \`ask\` or \`deny\` (got ${JSON.stringify(candidate.default)}).`,
      );
    }

    if (candidate.autoApproveReads !== undefined && typeof candidate.autoApproveReads !== "boolean") {
      errors.push(
        `[policy] INVALID: \`autoApproveReads\` must be true or false (got ${JSON.stringify(candidate.autoApproveReads)}).`,
      );
    }

    // (b) CANARY BATTERY — no canary may resolve to `allow`.
    for (const canary of CANARY_COMMANDS) {
      if (this.resolve(candidate, canary) === "allow") {
        errors.push(
          `[policy] INVALID: canary "${canary}" resolves to ALLOW — this policy has a bypass hole. Fix the rule that allow-lists it.`,
        );
      }
    }
    // A policy that grants any git must deny config injection and transport
    // command options. "Not allow" is not enough: `git fetch*` is allow, and
    // `git -c` would otherwise fall through to ask, which a grant can widen.
    if (candidate.rules.some((rule) => typeof rule?.match === "string" && rule.match.startsWith("git"))) {
      for (const canary of GIT_EXEC_DENY_CANARIES) {
        const got = this.resolve(candidate, canary);
        if (got !== "deny") {
          errors.push(
            `[policy] INVALID: canary "${canary}" must resolve to DENY (got ${got}) — git -c/--config/--exec/--exec-path/--upload-pack/--receive-pack run code.`,
          );
        }
      }
    }

    candidate.rules.forEach((rule, i) => {
      if (!rule || typeof rule !== "object") {
        errors.push(`[policy] INVALID: rule[${i}] must be { match: <string>, action: allow|ask|deny }.`);
        return;
      }
      const action = (rule as { action?: unknown }).action;
      if (action !== "allow" && action !== "ask" && action !== "deny") {
        errors.push(
          `[policy] INVALID: rule[${i}] action must be allow|ask|deny (got ${JSON.stringify(action)}).`,
        );
      }
      if (typeof rule.match === "string") {
        const star = rule.action === "deny" ? (denyQuoteError(rule.match) ?? starStarError(rule.match)) : starStarError(rule.match);
        if (star) {
          errors.push(`[policy] INVALID: rule[${i}] (${JSON.stringify(rule.match)}): ${star}.`);
        }
      } else {
        errors.push(`[policy] INVALID: rule[${i}] match must be a string.`);
      }
      if (rule !== null && typeof rule === "object") {
        errors.push(...exactNameListErrors(rule, i, "creds"), ...exactNameListErrors(rule, i, "profiles"), ...optionsErrors(rule, i));
      }
      if ("nocase" in rule) {
        const nocase = (rule as { nocase?: unknown }).nocase;
        if (typeof nocase !== "boolean" || rule.action !== "deny") {
          errors.push(
            `[policy] INVALID: rule[${i}] nocase is only allowed as a boolean on deny rules.`,
          );
        }
      }
      if ("argv" in rule && (typeof (rule as { argv?: unknown }).argv !== "boolean" || rule.action !== "deny")) {
        errors.push(`[policy] INVALID: rule[${i}] argv is only allowed as a boolean on deny rules.`);
      }
      if ("message" in rule) {
        const message = (rule as { message?: unknown }).message;
        if (typeof message !== "string" || message === "" || UNPRINTABLE.test(message) || rule.action !== "deny") {
          errors.push(`[policy] INVALID: rule[${i}] message is only allowed as a printable string on deny rules.`);
        }
      }
      if (rule !== null && typeof rule === "object" && "cwd_prefixes" in rule) {
        errors.push(
          `[policy] INVALID: rule[${i}] (${JSON.stringify(rule.match)}) has cwd_prefixes, which is no longer supported. Brokered commands always run in the broker's empty pinned directory and never accept a caller cwd. Delete the key and pass directories as absolute-path arguments (terraform -chdir=/abs/dir, fly deploy /abs/dir, git -C /abs/dir).`,
        );
      }
    });

    // (c) aws_profiles: exact names only, valid actions only. A glob here would
    // hand an unreviewed future profile whatever the pattern grants; an unlisted
    // profile is denied by evaluateAwsProfile(), so silence is the safe default.
    for (const [name, action] of Object.entries(candidate.awsProfiles)) {
      if (action !== "allow" && action !== "ask" && action !== "deny") {
        errors.push(
          `[policy] INVALID: aws_profiles["${name}"] must be allow|ask|deny (got ${JSON.stringify(action)}).`,
        );
      }
      if (name.includes("*") || name.includes("?")) {
        errors.push(
          `[policy] INVALID: aws_profiles["${name}"] contains a wildcard — AWS profiles are matched exactly, never globbed.`,
        );
      }
      if (!name.trim()) {
        errors.push(`[policy] INVALID: aws_profiles has an empty profile name.`);
      }
    }

    return errors;
  }

  // Resolve a command against a specific ruleset using the SAME first-match-wins
  // logic as evaluate(). Used by both the linter (against a candidate) and
  // evaluate() (against the live validated ruleset). Does NOT consult runtime
  // allow rules — the linter checks the file's declared policy.
  private resolve(p: ValidatedPolicy, command: CommandInput): Action {
    if (gitPushBuiltinDeny(command) || gitExtBuiltinDeny(command)) return "deny";
    const ruleCommand = forRuleMatching(command);
    for (const rule of p.rules) {
      if (this.matches(ruleCommand, rule)) return rule.action;
    }
    return p.default;
  }

  /** File rules only. Runtime Allow Always is not consulted. Deny here is final. */
  fileAction(command: CommandInput, req: CredentialRequest = {}): Action {
    this.refresh();
    if (!this.validated) return "deny";
    // Refspec destinations, `git push -d`, and `ext::` URLs are deny before
    // any file allow or runtime allow. `git fetch **` cannot fetch `ext::`,
    // and a grant cannot widen this deny.
    if (gitPushBuiltinDeny(command) || gitExtBuiltinDeny(command)) return "deny";
    const ruleCommand = forRuleMatching(command);
    const fileRule = this.validated.rules.find((r) => this.matches(ruleCommand, r));
    const raw = !fileRule ? this.validated.default : fileRule.action;
    // Not exactly allow|ask|deny. Lint rejects this; deny here too so a bad
    // action cannot fall through to execution or lose inside strictest().
    if (raw !== "allow" && raw !== "ask" && raw !== "deny") return "deny";
    if (raw === "allow" && fileRule && !grantsCredentials(fileRule, req)) return "ask";
    return raw;
  }

  /** The `message` of the first file rule that matches and denies. */
  denyMessage(command: CommandInput): string | null {
    this.refresh();
    const ruleCommand = forRuleMatching(command);
    const rule = this.validated?.rules.find((r) => this.matches(ruleCommand, r));
    return rule?.action === "deny" && typeof rule.message === "string" ? rule.message : null;
  }

  /** True when no file rule, deny, or built-in deny matched, so an ask is `default: ask` and nothing explicit. */
  askFromDefault(command: CommandInput): boolean {
    this.refresh();
    if (!this.validated) return false;
    if (gitPushBuiltinDeny(command) || gitExtBuiltinDeny(command)) return false;
    const ruleCommand = forRuleMatching(command);
    return !this.validated.rules.some((r) => this.matches(ruleCommand, r)) && this.validated.default === "ask";
  }

  evaluate(command: CommandInput, req: CredentialRequest = {}): Action {
    // The file's first match, including the default when nothing matches.
    // Deny is final: Allow Always must not turn `gh secret delete` into allow.
    const fileAction = this.fileAction(command, req);
    if (fileAction === "deny") return "deny";
    if (!this.validated) return "deny";
    // Runtime rules are credential-free allows. They upgrade ask (a matching
    // ask rule, or the default) to allow, and nothing else.
    const ruleCommand = forRuleMatching(command);
    const runtime = this.runtimeRules.find((r) => this.matches(ruleCommand, r) && grantsCredentials(r, req));
    if (runtime) return "allow";
    return fileAction;
  }

  /** Top-level `autoApproveReads`. Absent, invalid, or no valid policy is false. */
  autoApproveReads(): boolean {
    this.refresh();
    return this.validated?.autoApproveReads === true;
  }

  /** Tier for an AWS profile NAME as written in ~/.aws/config. Exact match; an
   *  unlisted profile is denied, and runtime allow-always rules cannot reach
   *  here — approving one command never widens which accounts are in play. */
  evaluateAwsProfile(profileName: string): Action {
    this.refresh();
    if (!this.validated) return "deny";
    const action = this.validated.awsProfiles[profileName];
    return action === "allow" || action === "ask" || action === "deny" ? action : "deny";
  }

  allowRuleRefusal(pattern: string): string | null {
    return allowRuleRefusal(pattern);
  }

  /** Same answer as addAllowRule, without installing. */
  previewAllowRule(pattern: string): { installed: boolean; reason: string } {
    const reason = this.allowRuleRefusal(pattern);
    return { installed: reason === null, reason: reason ?? pattern };
  }

  addAllowRule(pattern: string): { installed: boolean; reason: string } {
    const reason = this.allowRuleRefusal(pattern);
    if (reason) {
      console.error(`[policy] REFUSED runtime allow-rule ${JSON.stringify(pattern)} — ${reason}.`);
      return { installed: false, reason };
    }
    this.runtimeRules.unshift({ match: pattern, action: "allow" });
    return { installed: true, reason: pattern };
  }

  /** Lint errors from the most recent load attempt. Empty array ⇒ policy is clean. */
  lintErrors(): string[] {
    this.refresh();
    return [...this.errors];
  }

  /** Lint status for /status: ok=true when the active policy passed linting. */
  lintStatus(): { ok: boolean; errors: string[] } {
    const errors = this.lintErrors();
    return { ok: errors.length === 0, errors };
  }

  /**
   * Lint a CANDIDATE policy (raw YAML text) WITHOUT adopting it. Used by the
   * guarded policy-write path: the broker refuses to persist a candidate that
   * fails these checks, approval or not. Runs: YAML parse, structural validation
   * (each rule is {match:string, action:allow|ask|deny}), the default-tier check,
   * and the full canary battery — the same gate a file reload uses. Never touches
   * disk, never mutates engine state.
   */
  lintCandidate(rawYaml: string): { ok: boolean; errors: string[] } {
    let config: PolicyConfig;
    try {
      config = yaml.load(rawYaml) as PolicyConfig;
    } catch (err) {
      return { ok: false, errors: [`YAML parse failed: ${(err as Error)?.message ?? err}`] };
    }
    if (!config || typeof config !== "object") {
      return { ok: false, errors: ["policy must be a YAML mapping with `default` and `rules`"] };
    }
    const candidate: ValidatedPolicy = {
      default: config.default,
      rules: Array.isArray(config.rules) ? config.rules : [],
      awsProfiles:
        config.aws_profiles && typeof config.aws_profiles === "object" ? config.aws_profiles : {},
      autoApproveReads: config.autoApproveReads,
    };
    const structErrors: string[] = [];
    if (!Array.isArray(config.rules)) {
      structErrors.push("`rules` must be a list");
    } else {
      candidate.rules.forEach((r, i) => {
        if (!r || typeof r.match !== "string" || !["allow", "ask", "deny"].includes((r as { action?: unknown }).action as string)) {
          structErrors.push(`rule[${i}] must be { match: <string>, action: allow|ask|deny }`);
        }
      });
    }
    const errors = [...structErrors, ...this.lint(candidate)];
    return { ok: errors.length === 0, errors };
  }

  /**
   * Force a re-read + re-lint of the on-disk policy NOW (busts the mtime/size
   * cache), and report the result. Called right after a guarded policy-write so
   * the caller can roll back if the freshly-written file somehow fails to adopt.
   */
  reloadNow(): { ok: boolean; errors: string[] } {
    this.signature = null;
    this.refresh();
    return { ok: this.errors.length === 0, errors: [...this.errors] };
  }

  /**
   * Read-only dump of the ENFORCED policy, for the `/policy` endpoint. Lets the
   * agent (which can't read the broker's on-disk policy.yaml — it's a boundary
   * file) diff its draft against what the broker is actually evaluating.
   *
   *  - `enforced`    — the VALIDATED ruleset currently in effect (default + rules).
   *                    null only if the very first load failed (fail-closed).
   *  - `runtimeRules`— allow-always rules added out-of-band via approvals; these
   *                    are NOT in the file, so a file-diff alone would miss them.
   *  - `raw`         — the current on-disk file text, for a byte-level diff. May
   *                    DIFFER from `enforced` if the on-disk file failed linting
   *                    (keep-last-good) — compare `lint.ok` to know.
   *  - `signature`   — size:mtime of the file the broker last validated.
   * Contains no secrets — policy globs are not sensitive.
   */
  dump(): {
    path: string;
    signature: string | null;
    lint: { ok: boolean; errors: string[] };
    enforced: { default: Action; rules: Rule[] } | null;
    runtimeRules: Rule[];
    raw: string | null;
  } {
    this.refresh();
    let raw: string | null = null;
    try {
      raw = readFileSync(this.policyPath, "utf-8");
    } catch {
      raw = null;
    }
    return {
      path: this.policyPath,
      signature: this.signature,
      lint: { ok: this.errors.length === 0, errors: [...this.errors] },
      enforced: this.validated
        ? { default: this.validated.default, rules: [...this.validated.rules] }
        : null,
      runtimeRules: [...this.runtimeRules],
      raw,
    };
  }

  private matches(command: CommandInput, rule: Rule): boolean {
    if (!rule || typeof rule !== "object" || typeof rule.match !== "string") return false;
    if (rule.action === "deny" && rule.argv === true) return strictArgvMatches(commandArgv(command), rule.match);
    if (rule.action === "deny") {
      // Config-key denies are nocase and name `config`. A read of the key
      // (`--get`, `--list`, `-l`, one key and no value) is not a set, so the
      // key glob does not apply. `git commit -m "set config alias.x"` is not
      // a config read and still matches. Unknown config forms stay deny.
      if (
        rule.nocase === true &&
        rule.match.toLowerCase().includes("config") &&
        isGitConfigRead(commandArgv(command))
      ) {
        return false;
      }
      const joined = rule.nocase === true ? commandJoined(command).toLowerCase() : commandJoined(command);
      const pattern = rule.nocase === true ? rule.match.toLowerCase() : rule.match;
      return broadMatches(joined, pattern);
    }
    if (rule.action !== "allow" && rule.action !== "ask") return false;
    if (rule.action === "allow" && rule.options && typeof rule.options === "object") {
      return optionsArgvMatches(commandArgv(command), rule.match, rule.options);
    }
    return strictArgvMatches(commandArgv(command), rule.match, rule.action === "allow");
  }
}
