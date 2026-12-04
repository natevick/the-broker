// Ported from eldar-reference/credential-proxy/src/op.ts.
// Lazy + cached fetch of credentials from 1Password Environments via `op`.
//   - Each 1Password account contributes a service-account token via
//     OP_ACCOUNT_<NAME>_TOKEN.
//   - Each profile resolves to (account, env): OP_PROFILE_<NAME>_ACCOUNT +
//     OP_PROFILE_<NAME>_ENV. Several profiles can share one account/token.
// Read-through file cache at $SECRETS_CACHE_DIR/<profile>.env (mode 0600).
// Cache lives in your domain only; agent cannot read it.
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import * as fs from "node:fs";
import * as path from "node:path";

const execFileP = promisify(execFile);

const OP_BIN = process.env.OP_PATH || "op";
const OP_TIMEOUT_MS = parseInt(process.env.OP_TIMEOUT_MS || "15000", 10);
const CACHE_DIR = process.env.SECRETS_CACHE_DIR || "/home/agent/the-broker/run/cache";

export class OpError extends Error {
  constructor(public readonly key: string | undefined, message: string) {
    super(message);
    this.name = "OpError";
  }
}

export interface Profile {
  name: string;
  account: string;
  token: string;
  envId: string;
}

interface Registry {
  profiles: Map<string, Profile>;
  warnings: string[];
}

/** Canonical 1Password profile name: lowercase, hyphens become underscores. */
export const canon = (s: string) => s.toLowerCase().replace(/-/g, "_");

export function loadProfiles(env: NodeJS.ProcessEnv = process.env): Registry {
  const accountTokens = new Map<string, string>();
  const raw = new Map<string, { account?: string; envId?: string }>();
  const warnings: string[] = [];

  for (const [k, v] of Object.entries(env)) {
    if (!v) continue;
    let m: RegExpExecArray | null;
    if ((m = /^OP_ACCOUNT_(.+)_TOKEN$/.exec(k))) {
      accountTokens.set(canon(m[1]!), v);
    } else if ((m = /^OP_PROFILE_(.+)_ACCOUNT$/.exec(k))) {
      const name = canon(m[1]!);
      const entry = raw.get(name) ?? {};
      entry.account = canon(v);
      raw.set(name, entry);
    } else if ((m = /^OP_PROFILE_(.+)_ENV$/.exec(k))) {
      const name = canon(m[1]!);
      const entry = raw.get(name) ?? {};
      entry.envId = v;
      raw.set(name, entry);
    }
  }

  const profiles = new Map<string, Profile>();
  for (const [name, p] of raw) {
    const upper = name.toUpperCase();
    if (!p.account) {
      warnings.push(`profile '${name}': missing OP_PROFILE_${upper}_ACCOUNT — excluded`);
      continue;
    }
    if (!p.envId) {
      warnings.push(`profile '${name}': missing OP_PROFILE_${upper}_ENV — excluded`);
      continue;
    }
    const token = accountTokens.get(p.account);
    if (!token) {
      warnings.push(
        `profile '${name}': references account '${p.account}' but ` +
          `OP_ACCOUNT_${p.account.toUpperCase()}_TOKEN is not set — excluded`,
      );
      continue;
    }
    profiles.set(name, { name, account: p.account, token, envId: p.envId });
  }
  return { profiles, warnings };
}

const registry = loadProfiles();
for (const w of registry.warnings) console.warn(`[op] ${w}`);

export function listProfiles(): string[] {
  return [...registry.profiles.keys()].sort();
}

export function getProfile(name: string): Profile | undefined {
  return registry.profiles.get(canon(name));
}

function parseDotenv(input: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of input.split(/\r?\n/)) {
    const line = raw.replace(/^\s+/, "");
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    const key = line.slice(0, eq).trim();
    let val = line.slice(eq + 1);
    if (
      (val.startsWith('"') && val.endsWith('"')) ||
      (val.startsWith("'") && val.endsWith("'"))
    ) {
      val = val.slice(1, -1);
    }
    out[key] = val;
  }
  return out;
}

function cacheFileFor(profile: Profile): string {
  return path.join(CACHE_DIR, `${profile.name}.env`);
}

function writeCacheAtomic(profile: Profile, dotenv: string): void {
  try {
    fs.mkdirSync(CACHE_DIR, { recursive: true, mode: 0o700 });
  } catch {}
  const target = cacheFileFor(profile);
  const tmp = `${target}.tmp.${process.pid}`;
  try {
    fs.writeFileSync(tmp, dotenv, { mode: 0o600 });
    fs.renameSync(tmp, target);
  } catch (err) {
    try { fs.unlinkSync(tmp); } catch {}
    console.warn(`[op] cache write failed for ${profile.name}: ${(err as Error)?.message ?? err}`);
  }
}

export async function readEnvironment(
  profile: Profile,
): Promise<Record<string, string>> {
  // NO CACHING. Fetch live from 1Password on every call — secrets must never be
  // written to disk (no credential at rest). Costs one `op environment read` per
  // request, which is the price of the boundary we want.
  try {
    const { stdout } = await execFileP(
      OP_BIN,
      ["environment", "read", profile.envId],
      {
        env: {
          PATH: process.env.PATH || "/usr/local/bin:/usr/bin:/bin",
          HOME: process.env.HOME || "/tmp",
          OP_SERVICE_ACCOUNT_TOKEN: profile.token,
        },
        timeout: OP_TIMEOUT_MS,
        maxBuffer: 1024 * 1024,
      },
    );
    return parseDotenv(stdout);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    throw new OpError(
      undefined,
      `op environment read failed for profile '${profile.name}': ${msg.slice(0, 500)}`,
    );
  }
}

export function isCached(profile: Profile): boolean {
  return fs.existsSync(cacheFileFor(profile));
}

export function opStatus() {
  return {
    profiles: listProfiles().map((name) => {
      const p = registry.profiles.get(name)!;
      return { name, account: p.account, environmentId: p.envId };
    }),
    warnings: registry.warnings,
  };
}
