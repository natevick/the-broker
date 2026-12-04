import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { exactGrantPattern } from "../src/grants.ts";
import { parsePattern, strictArgvMatches } from "../src/policy.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const cases = JSON.parse(readFileSync(join(root, "test", "fixtures", "grant-prefill.json"), "utf8")) as { name: string; argv: string[]; pattern: string }[];

for (const { name, argv, pattern } of cases) {
  const parsed = parsePattern(pattern);
  const tokens = "tokens" in parsed ? parsed.tokens : [];
  ok(`${name}: parses back to exactly the argv`, JSON.stringify(tokens.map((t) => t.text)) === JSON.stringify(argv), JSON.stringify(parsed));
  ok(`${name}: argv0 is a plain token`, tokens.length > 0 && !tokens[0]!.quoted);
  ok(`${name}: every token with a star is a quoted literal`, tokens.every((t) => t.quoted || !t.text.includes("*")));
  ok(`${name}: strictArgvMatches accepts the argv`, strictArgvMatches(argv, pattern));
  ok(`${name}: it is one line of at most 500 characters`, pattern.length <= 500 && !/[\r\n]/.test(pattern));
  ok(`${name}: the broker builds the same exact pattern as the web app and the TUI`, exactGrantPattern(argv) === pattern, String(exactGrantPattern(argv)));
  const changed = argv.map((token, i) => (i === argv.length - 1 ? `${token}x` : token));
  ok(`${name}: it does not match a different argv`, !strictArgvMatches(changed, pattern));
}

ok("a quoted star matches only a literal star, never another argument", strictArgvMatches(["echo", "*"], 'echo "*"') && !strictArgvMatches(["echo", "anything"], 'echo "*"'));

const EXPECTED = cases.length * 7 + 1;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
