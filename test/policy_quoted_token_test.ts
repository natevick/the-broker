import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { GrantStore } from "../src/grants.ts";
import { PolicyEngine, allowAlwaysPattern, canariesOpenedBy, commandArgv, parsePattern, runtimeArgv0Error, starStarError, strictArgvMatches } from "../src/policy.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const dir = mkdtempSync(join(tmpdir(), "policy-quoted-"));
function engineFor(yaml: string): PolicyEngine {
  const path = join(dir, `p${n}.yaml`);
  writeFileSync(path, yaml);
  return new PolicyEngine(path);
}
const tokens = (pattern: string): string[] | string => {
  const parsed = parsePattern(pattern);
  return "error" in parsed ? parsed.error : parsed.tokens.map((t) => (t.quoted ? `"${t.text}"` : t.text));
};
const isError = (pattern: string) => "error" in parsePattern(pattern);

ok("parse: plain tokens split on whitespace", JSON.stringify(tokens("git  status\t**")) === JSON.stringify(["git", "status", "**"]));
ok("parse: a quoted token keeps its spaces", JSON.stringify(tokens('psql -c "select 1"')) === JSON.stringify(["psql", "-c", '"select 1"']));
ok("parse: quoted * stays a literal star", JSON.stringify(tokens('echo "count(*)"')) === JSON.stringify(["echo", '"count(*)"']));
ok("parse: \\\" and \\\\ are the escapes", JSON.stringify(tokens('echo "a\\"b\\\\c"')) === JSON.stringify(["echo", '"a"b\\c"']));
ok("parse: an empty quoted token is one empty token", JSON.stringify(tokens('echo ""')) === JSON.stringify(["echo", '""']));
ok("parse: a quoted token may be last or first", JSON.stringify(tokens('"a b" "c d"')) === JSON.stringify(['"a b"', '"c d"']));
ok("parse: an unterminated quote is an error", isError('echo "abc'));
ok("parse: a lone quote is an error", isError('echo "'));
ok("parse: an escaped closing quote leaves the token unterminated", isError('echo "abc\\"'));
ok("parse: an unknown escape is an error", isError('echo "a\\nb"'));
ok("parse: a trailing backslash inside quotes is an error", isError('echo "a\\'));
ok("parse: text glued after the closing quote is an error", isError('echo "a"b'));
ok("parse: a quote inside an unquoted token is an error", isError('echo a"b c"'));
ok("parse: --opt=\"x y\" is an error, not a silent literal", isError('cmd --opt="x y"'));
ok("parse: a backslash outside quotes is literal", JSON.stringify(tokens("echo a\\b")) === JSON.stringify(["echo", "a\\b"]));

ok("match: a quoted token equals one argv token with spaces", strictArgvMatches(["psql", "-c", "select 1"], 'psql -c "select 1"'));
ok("match: the same words as separate argv tokens do not match", !strictArgvMatches(["psql", "-c", "select", "1"], 'psql -c "select 1"'));
ok("match: the whitespace-split pattern does not match the one-token argv", !strictArgvMatches(["psql", "-c", "select 1"], "psql -c select 1"));
ok("match: quoted * matches only a literal star", strictArgvMatches(["echo", "*"], 'echo "*"') && !strictArgvMatches(["echo", "x"], 'echo "*"'));
ok("match: count(*) inside quotes is not a glob", strictArgvMatches(["q", "count(*)"], 'q "count(*)"') && !strictArgvMatches(["q", "count(1)"], 'q "count(*)"'));
ok("match: a quoted token may start with a dash", strictArgvMatches(["tool", "--flag"], 'tool "--flag"') && !strictArgvMatches(["tool", "--flag2"], 'tool "--flag"'));
ok("match: a quoted ** is a literal, not the rest of argv", strictArgvMatches(["tool", "**"], 'tool "**"') && !strictArgvMatches(["tool", "a"], 'tool "**"'));
ok("match: a quoted ** does not stretch", !strictArgvMatches(["tool", "**", "extra"], 'tool "**"'));
ok("match: escaped quote and backslash are literal in argv", strictArgvMatches(["echo", 'a"b\\c'], 'echo "a\\"b\\\\c"'));
ok("match: a longer argv than the pattern does not match", !strictArgvMatches(["psql", "-c", "select 1", "extra"], 'psql -c "select 1"'));
ok("match: the empty quoted token matches the empty argv token", strictArgvMatches(["echo", ""], 'echo ""') && !strictArgvMatches(["echo"], 'echo ""'));
ok("match: a pattern with a parse error matches nothing", !strictArgvMatches(["echo", "abc"], 'echo "abc'));
ok("match: ** after a quoted token is still the rest", strictArgvMatches(["tool", "a b", "x", "y"], 'tool "a b" **') && !strictArgvMatches(["tool", "a b", "-x"], 'tool "a b" **'));

ok("lint helper: ** mid-pattern still errors with quotes around", starStarError('tool ** "a b"') !== null);
ok("lint helper: a quoted ** mid-pattern is fine", starStarError('tool "**" "a b"') === null);
ok("lint helper: an unterminated quote is reported", (starStarError('tool "a') ?? "").includes("unterminated"));

{
  const good = engineFor('default: ask\nrules:\n  - match: "psql -c \\"select 1\\""\n    action: allow\n');
  ok("policy: a quoted allow rule lints", good.lintErrors().length === 0, good.lintErrors().join("; "));
  ok("policy: the one-token argv is allow", good.evaluate(["psql", "-c", "select 1"]) === "allow");
  ok("policy: any other SQL is ask", good.evaluate(["psql", "-c", "select 2"]) === "ask");
  ok("policy: an extra -c is ask", good.evaluate(["psql", "-c", "select 1", "-c", "drop table x"]) === "ask");
  ok("policy: the whitespace-split argv is ask", good.evaluate(["psql", "-c", "select", "1"]) === "ask");
  ok("policy: the string canary form never matches a spaced token", good.evaluate("psql -c select 1") === "ask");
}
{
  const askRule = engineFor('default: deny\nrules:\n  - match: "psql -c \\"select 1\\""\n    action: ask\n');
  ok("policy: a quoted ask rule lints and asks", askRule.lintErrors().length === 0 && askRule.evaluate(["psql", "-c", "select 1"]) === "ask");
}
{
  const bad = engineFor('default: ask\nrules:\n  - match: "psql -c \\"select 1"\n    action: allow\n');
  ok("policy: an unterminated quote fails lint", bad.lintErrors().some((e) => e.includes("unterminated")), bad.lintErrors().join("; "));
  ok("policy: and fails closed on first load", bad.evaluate(["psql", "-c", "select 1"]) === "deny");
}
{
  const path = join(dir, "reload.yaml");
  writeFileSync(path, 'default: ask\nrules:\n  - match: "echo **"\n    action: allow\n');
  const reload = new PolicyEngine(path);
  ok("policy: reload baseline allows echo", reload.evaluate(["echo", "hi"]) === "allow");
  writeFileSync(path, 'default: ask\nrules:\n  - match: "echo \\"x"\n    action: allow\n  - match: "ls **"\n    action: allow\n');
  ok("policy: a reload with an unterminated quote keeps the last good policy", reload.evaluate(["ls"]) === "ask" && reload.evaluate(["echo", "hi"]) === "allow");
}
{
  const deny = engineFor('default: ask\nrules:\n  - match: "rm \\"-rf\\""\n    action: deny\n');
  ok("policy: a quoted deny rule is rejected", deny.lintErrors().some((e) => e.includes("quotes are only for allow and ask")), deny.lintErrors().join("; "));
  const probe = deny.lintCandidate('default: ask\nrules:\n  - match: "rm \\"-rf\\""\n    action: deny\n');
  ok("policy: lintCandidate rejects it too", !probe.ok);
  const plain = engineFor("default: ask\nrules:\n  - match: \"rm -rf*\"\n    action: deny\n");
  ok("policy: an unquoted deny still globs the joined command", plain.evaluate(["rm", "-rf", "/x y"]) === "deny");
}
{
  const grant = engineFor("default: ask\nrules: []\n");
  grant.addAllowRule('"bash" **');
  ok("allow always: a quoted argv0 is refused", grant.dump().runtimeRules.length === 0 && runtimeArgv0Error('"bash" **') !== null);
  grant.addAllowRule('echo "a b');
  ok("allow always: an unterminated quote is refused", grant.dump().runtimeRules.length === 0);
  grant.addAllowRule("echo **");
  ok("allow always: a plain pattern installs", grant.dump().runtimeRules.length === 1);
  const probe = engineFor("default: ask\nrules: []\n");
  probe.addAllowRule('tool "bash x"');
  ok("allow always: a quoted tail installs and matches only that token", probe.evaluate(["tool", "bash x"]) === "allow" && probe.evaluate(["tool", "bash", "x"]) === "ask");
}

{
  const hooks = {
    awsAllowed: () => true,
    onEvent: () => {},
    fileAction: (c: string | readonly string[]) => (commandArgv(c)[1] === "-rf" ? ("deny" as const) : ("ask" as const)),
  };
  const grants = new GrantStore(join(dir, "grants.json"), hooks);
  grants.load();
  const make = (match: string) => grants.apply("create", { match, duration: "indefinite" });
  const spaced = make('echo "a b *"');
  ok("grant: a quoted pattern with a space and a star is accepted", spaced.ok, JSON.stringify(spaced));
  ok("grant: the quoted star is literal, so only that exact token matches", !!grants.find(["echo", "a b *"], { creds: [] }) && !grants.find(["echo", "a b x"], { creds: [] }));
  ok("grant: the quoted token is not split on its space", !grants.find(["echo", "a", "b", "*"], { creds: [] }));
  ok("grant: a quoted star never becomes a wildcard", (() => { const r = make('tool "*"'); return r.ok && !!grants.find(["tool", "*"], { creds: [] }) && !grants.find(["tool", "anything"], { creds: [] }); })());
  ok("grant: an unterminated quote is refused", !make('echo "a b').ok);
  ok("grant: a quote inside an unquoted token is refused", !make('echo a"b c"').ok);
  ok("grant: a quoted canary is still a canary", !make('"bash" x').ok && canariesOpenedBy('"bash" x').length > 0);
  ok("grant: a quoted token that hits a file deny is refused", !make('rm "-rf" x').ok);
  ok("grant: a quoted ** is the literal token, not the rest of argv", (() => { const r = make('tool2 "**"'); return r.ok && !!grants.find(["tool2", "**"], { creds: [] }) && !grants.find(["tool2", "a"], { creds: [] }); })());
  const pending = grants.apply("create", {}, { action: 'echo "x"', argv: ["echo", '"x"'], creds: [] });
  ok("grant: a pending argv with a quote must be typed explicitly", !pending.ok && pending.error.includes("Type the pattern explicitly"), JSON.stringify(pending));
  const typed = grants.apply("create", { match: 'echo "\\"x\\""' }, { action: 'echo "x"', argv: ["echo", '"x"'], creds: [] });
  ok("grant: the typed escaped form matches the pending argv with literal quotes", typed.ok && !!grants.find(["echo", '"x"'], { creds: [] }), JSON.stringify(typed));
}
{
  const engine = engineFor("default: ask\nrules: []\n");
  ok("allow always: a literal quoted tail installs", engine.addAllowRule('echo "a b *" **').installed);
  ok("allow always: the star in the quoted tail is literal", engine.evaluate(["echo", "a b *"]) === "allow" && engine.evaluate(["echo", "a b x"]) === "ask");
  ok("allow always: a quoted canary token is refused", !engine.addAllowRule('tee "/home/operator/the-broker/.env"').installed && !engine.addAllowRule('"bash" x').installed);
  ok("allow always: a quoted argv0 is refused", !engine.previewAllowRule('"git" status **').installed);
  ok("allow always: the writer never emits quotes for an argv token that has one", allowAlwaysPattern(["git", '"status"']) === null && allowAlwaysPattern(["git", "status", '"x y"']) === "git status **");
}

rmSync(dir, { recursive: true, force: true });
console.log(`${n} assertions executed, ${failed} failed`);
process.exit(failed === 0 ? 0 : 1);
