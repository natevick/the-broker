// Minimal zero-dependency .env loader. Loads KEY=VALUE lines from the broker's
// .env into process.env WITHOUT overriding vars already set in the real
// environment. Imported FIRST by index.ts so it runs before op.ts's
// module-level profile scan (loadProfiles() reads process.env at import time).
import * as fs from "node:fs";
import * as path from "node:path";

const envPath = process.env.BROKER_ENV_FILE || path.join(process.cwd(), ".env");
try {
  const raw = fs.readFileSync(envPath, "utf-8");
  let n = 0;
  for (const line0 of raw.split(/\r?\n/)) {
    const line = line0.replace(/^\s+/, "");
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    const key = line.slice(0, eq).trim();
    if (key in process.env) continue; // real env wins
    let val = line.slice(eq + 1).trim();
    if (
      (val.startsWith('"') && val.endsWith('"')) ||
      (val.startsWith("'") && val.endsWith("'"))
    ) {
      val = val.slice(1, -1);
    }
    process.env[key] = val;
    n++;
  }
  console.log(`[env] loaded ${n} vars from ${envPath}`);
} catch {
  // no .env — fine, rely on the real environment
}
