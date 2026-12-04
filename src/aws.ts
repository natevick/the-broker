// AWS SSO credential minting. The broker resolves a profile name to a concrete
// (account, role) BEFORE policy runs, mints short-lived STS creds, and injects
// them into exactly one child process. See docs/aws.md for the threat model.
import { execFile, spawn } from "node:child_process";
import { promisify } from "node:util";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import * as crypto from "node:crypto";

const execFileP = promisify(execFile);

const AWS_HOME = process.env.AWS_HOME || path.join(os.homedir(), ".aws");
const AWS_CONFIG_FILE = process.env.AWS_CONFIG_FILE || path.join(AWS_HOME, "config");
const AWS_SSO_CACHE_DIR = process.env.AWS_SSO_CACHE_DIR || path.join(AWS_HOME, "sso", "cache");
const AWS_BIN = process.env.AWS_BIN || "aws";
const AWS_TIMEOUT_MS = Number(process.env.AWS_TIMEOUT_MS ?? 15_000);
const AWS_LOGIN_TIMEOUT_MS = Number(process.env.AWS_LOGIN_TIMEOUT_MS ?? 660_000);
const EXPIRY_BUFFER_MS = 60_000;

export const AWS_CREDENTIAL_NAMES = ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"];

export class AwsError extends Error {
  constructor(public readonly profile: string | undefined, message: string) {
    super(message);
    this.name = "AwsError";
  }
}

/** A profile name that has been checked against ~/.aws/config and resolved to a
 *  concrete account + role. Credentials can only be minted from one of these —
 *  see mintFor(), which takes no strings. */
export interface ResolvedProfile {
  readonly name: string;
  readonly accountId: string;
  readonly roleName: string;
  readonly region?: string;
  readonly sessionName: string;
  readonly startUrl?: string;
  readonly ssoRegion: string;
}

export interface AwsCreds {
  AWS_ACCESS_KEY_ID: string;
  AWS_SECRET_ACCESS_KEY: string;
  AWS_SESSION_TOKEN: string;
  AWS_DEFAULT_REGION?: string;
}

interface RawProfile {
  name: string;
  ssoSession?: string;
  ssoStartUrl?: string;
  ssoRegion?: string;
  ssoAccountId?: string;
  ssoRoleName?: string;
  region?: string;
}

export interface SsoSession {
  name: string;
  startUrl?: string;
  ssoRegion?: string;
}

interface AwsConfig {
  profiles: Map<string, RawProfile>;
  sessions: Map<string, SsoSession>;
}

function parseConfig(text: string): AwsConfig {
  const profiles = new Map<string, RawProfile>();
  const sessions = new Map<string, SsoSession>();
  let current: { kind: "profile" | "sso-session" | "other"; name: string } | null = null;
  let entry: Record<string, string> = {};

  const flush = () => {
    if (!current) return;
    if (current.kind === "profile") {
      profiles.set(current.name, {
        name: current.name,
        ssoSession: entry.sso_session,
        ssoStartUrl: entry.sso_start_url,
        ssoRegion: entry.sso_region,
        ssoAccountId: entry.sso_account_id,
        ssoRoleName: entry.sso_role_name,
        region: entry.region,
      });
    } else if (current.kind === "sso-session") {
      sessions.set(current.name, {
        name: current.name,
        startUrl: entry.sso_start_url,
        ssoRegion: entry.sso_region,
      });
    }
    entry = {};
  };

  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith(";") || line.startsWith("#")) continue;
    if (line.startsWith("[") && line.endsWith("]")) {
      flush();
      const inner = line.slice(1, -1).trim();
      if (inner === "default") current = { kind: "profile", name: "default" };
      else if (inner.startsWith("profile ")) current = { kind: "profile", name: inner.slice(8).trim() };
      else if (inner.startsWith("sso-session ")) current = { kind: "sso-session", name: inner.slice(12).trim() };
      else current = { kind: "other", name: inner };
      continue;
    }
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    entry[line.slice(0, eq).trim()] = line.slice(eq + 1).trim();
  }
  flush();
  return { profiles, sessions };
}

function readConfig(): AwsConfig {
  let text: string;
  try {
    text = fs.readFileSync(AWS_CONFIG_FILE, "utf-8");
  } catch (err) {
    throw new AwsError(undefined, `AWS config not readable at ${AWS_CONFIG_FILE}: ${(err as Error).message}`);
  }
  return parseConfig(text);
}

function resolveOne(cfg: AwsConfig, raw: RawProfile): ResolvedProfile | null {
  if (!raw.ssoAccountId || !raw.ssoRoleName) return null;
  let session: SsoSession | undefined;
  if (raw.ssoSession) {
    session = cfg.sessions.get(raw.ssoSession);
    if (!session) return null;
  } else if (raw.ssoStartUrl) {
    session = { name: raw.ssoStartUrl, startUrl: raw.ssoStartUrl, ssoRegion: raw.ssoRegion };
  } else {
    return null;
  }
  const ssoRegion = session.ssoRegion ?? raw.ssoRegion;
  if (!ssoRegion) return null;
  return {
    name: raw.name,
    accountId: raw.ssoAccountId,
    roleName: raw.ssoRoleName,
    region: raw.region,
    sessionName: session.name,
    startUrl: session.startUrl,
    ssoRegion,
  };
}

/** Every usable SSO profile, for `broker-run --aws-profiles`. Names, accounts
 *  and roles only — never credentials. */
export function listProfiles(): ResolvedProfile[] {
  let cfg: AwsConfig;
  try {
    cfg = readConfig();
  } catch {
    return [];
  }
  const out: ResolvedProfile[] = [];
  for (const raw of cfg.profiles.values()) {
    const resolved = resolveOne(cfg, raw);
    if (resolved) out.push(resolved);
  }
  return out.sort((a, b) => a.name.localeCompare(b.name));
}

/** Resolve a requested name against ~/.aws/config. Returns null for anything
 *  not present and usable; the caller MUST deny on null rather than falling
 *  through to a cache or a mint. */
export function resolveProfile(name: string): ResolvedProfile | null {
  let cfg: AwsConfig;
  try {
    cfg = readConfig();
  } catch {
    return null;
  }
  const raw = cfg.profiles.get(name);
  if (!raw) return null;
  return resolveOne(cfg, raw);
}

export function resolveSsoSession(name: string): SsoSession | null {
  let cfg: AwsConfig;
  try {
    cfg = readConfig();
  } catch {
    return null;
  }
  return cfg.sessions.get(name) ?? null;
}

export function listSsoSessions(): string[] {
  try {
    return [...readConfig().sessions.keys()].sort();
  } catch {
    return [];
  }
}

interface SsoTokenCache {
  accessToken: string;
  expiresAt: string;
  refreshToken?: string;
  clientId?: string;
  clientSecret?: string;
  region?: string;
  startUrl?: string;
  sessionName?: string;
  [k: string]: unknown;
}

function readSsoToken(p: { sessionName: string; startUrl?: string }): { path: string; cache: SsoTokenCache } | null {
  const candidates = [crypto.createHash("sha1").update(p.sessionName).digest("hex") + ".json"];
  if (p.startUrl) candidates.push(crypto.createHash("sha1").update(p.startUrl).digest("hex") + ".json");
  for (const c of candidates) {
    const f = path.join(AWS_SSO_CACHE_DIR, c);
    if (!fs.existsSync(f)) continue;
    try {
      const parsed = JSON.parse(fs.readFileSync(f, "utf-8")) as SsoTokenCache;
      if (parsed.accessToken && parsed.expiresAt) return { path: f, cache: parsed };
    } catch {}
  }
  if (!fs.existsSync(AWS_SSO_CACHE_DIR)) return null;
  for (const f of fs.readdirSync(AWS_SSO_CACHE_DIR)) {
    if (!f.endsWith(".json")) continue;
    try {
      const full = path.join(AWS_SSO_CACHE_DIR, f);
      const parsed = JSON.parse(fs.readFileSync(full, "utf-8")) as SsoTokenCache;
      const match = parsed.sessionName === p.sessionName || (!!p.startUrl && parsed.startUrl === p.startUrl);
      if (match && parsed.accessToken && parsed.expiresAt) return { path: full, cache: parsed };
    } catch {}
  }
  return null;
}

// AWS rotates the refresh token on every successful refresh and rejects reuse,
// so the new one must be persisted. Single-flighted per token file: two
// concurrent refreshes would race, and the loser invalidates the session.
const refreshInFlight = new Map<string, Promise<SsoTokenCache | null>>();

function refreshSsoToken(file: string, cache: SsoTokenCache): Promise<SsoTokenCache | null> {
  const existing = refreshInFlight.get(file);
  if (existing) return existing;
  const p = doRefresh(file, cache).finally(() => refreshInFlight.delete(file));
  refreshInFlight.set(file, p);
  return p;
}

async function doRefresh(file: string, cache: SsoTokenCache): Promise<SsoTokenCache | null> {
  if (!cache.refreshToken || !cache.clientId || !cache.clientSecret || !cache.region) return null;
  let res: Response;
  try {
    res = await fetch(`https://oidc.${cache.region}.amazonaws.com/token`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        grantType: "refresh_token",
        clientId: cache.clientId,
        clientSecret: cache.clientSecret,
        refreshToken: cache.refreshToken,
      }),
      signal: AbortSignal.timeout(AWS_TIMEOUT_MS),
    });
  } catch (err) {
    console.error(`[aws] SSO refresh failed: ${(err as Error).message}`);
    return null;
  }
  if (!res.ok) {
    console.error(`[aws] SSO refresh ${res.status}`);
    return null;
  }
  let json: { accessToken?: string; expiresIn?: number; refreshToken?: string };
  try {
    json = (await res.json()) as typeof json;
  } catch {
    return null;
  }
  if (!json.accessToken || typeof json.expiresIn !== "number") return null;
  const updated: SsoTokenCache = {
    ...cache,
    accessToken: json.accessToken,
    expiresAt: new Date(Date.now() + json.expiresIn * 1000).toISOString(),
    refreshToken: json.refreshToken ?? cache.refreshToken,
  };
  try {
    const tmp = `${file}.tmp.${process.pid}`;
    fs.writeFileSync(tmp, JSON.stringify(updated), { mode: 0o600 });
    fs.renameSync(tmp, file);
  } catch (err) {
    console.error(`[aws] SSO refresh write-back failed: ${(err as Error).message}`);
  }
  return updated;
}

interface CacheEntry {
  creds: AwsCreds;
  expiresAt: number;
}

// In-memory only, deliberately: the broker is long-lived, so a disk cache buys
// nothing and puts live STS creds on the filesystem. A restart re-mints.
const credCache = new Map<string, CacheEntry>();
const mintInFlight = new Map<string, Promise<AwsCreds>>();

// Keyed on the resolved identity, not the alias — re-pointing a profile at a
// different role in ~/.aws/config misses the cache instead of serving the
// previous role's credentials.
function cacheKey(p: ResolvedProfile): string {
  return [p.name, p.accountId, p.roleName].join("\u0000");
}

/** Mint (or reuse) short-lived STS credentials. Takes a ResolvedProfile, so it
 *  cannot be reached with an unvalidated name. */
export function mintFor(p: ResolvedProfile): Promise<AwsCreds> {
  const key = cacheKey(p);
  const hit = credCache.get(key);
  if (hit && hit.expiresAt - Date.now() > EXPIRY_BUFFER_MS) return Promise.resolve(hit.creds);
  credCache.delete(key);
  const existing = mintInFlight.get(key);
  if (existing) return existing;
  const p2 = doMint(p, key).finally(() => mintInFlight.delete(key));
  mintInFlight.set(key, p2);
  return p2;
}

async function doMint(p: ResolvedProfile, key: string): Promise<AwsCreds> {
  const entry = readSsoToken(p);
  const loginHint = `broker-run --aws-login ${p.sessionName}\n  (or, on the broker host: aws sso login --sso-session ${p.sessionName} --use-device-code --no-browser)`;
  if (!entry) {
    throw new AwsError(p.name, `No cached SSO token for sso-session '${p.sessionName}'. Refresh with:\n  ${loginHint}`);
  }
  let accessToken = entry.cache.accessToken;
  let expiresAt = new Date(entry.cache.expiresAt).getTime();
  if (expiresAt - Date.now() < EXPIRY_BUFFER_MS) {
    const refreshed = await refreshSsoToken(entry.path, entry.cache);
    if (refreshed) {
      accessToken = refreshed.accessToken;
      expiresAt = new Date(refreshed.expiresAt).getTime();
    }
  }
  if (!(expiresAt > Date.now())) {
    throw new AwsError(p.name, `SSO session '${p.sessionName}' expired and could not be refreshed. Refresh with:\n  ${loginHint}`);
  }

  let stdout: string;
  try {
    const res = await execFileP(
      AWS_BIN,
      [
        "sso", "get-role-credentials",
        "--role-name", p.roleName,
        "--account-id", p.accountId,
        "--access-token", accessToken,
        "--region", p.ssoRegion,
        "--output", "json",
      ],
      {
        env: { PATH: process.env.PATH || "/usr/local/bin:/usr/bin:/bin", HOME: os.homedir() },
        timeout: AWS_TIMEOUT_MS,
        maxBuffer: 1024 * 1024,
      },
    );
    stdout = res.stdout;
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    throw new AwsError(p.name, `aws sso get-role-credentials failed for '${p.name}': ${msg.slice(0, 300)}`);
  }

  let parsed: { roleCredentials?: { accessKeyId?: string; secretAccessKey?: string; sessionToken?: string; expiration?: number } };
  try {
    parsed = JSON.parse(stdout);
  } catch {
    throw new AwsError(p.name, `aws sso get-role-credentials returned non-JSON for '${p.name}'`);
  }
  const rc = parsed.roleCredentials;
  if (!rc?.accessKeyId || !rc?.secretAccessKey || !rc?.sessionToken) {
    throw new AwsError(p.name, `aws sso get-role-credentials response incomplete for '${p.name}'`);
  }

  const creds: AwsCreds = {
    AWS_ACCESS_KEY_ID: rc.accessKeyId,
    AWS_SECRET_ACCESS_KEY: rc.secretAccessKey,
    AWS_SESSION_TOKEN: rc.sessionToken,
  };
  if (p.region) creds.AWS_DEFAULT_REGION = p.region;
  credCache.set(key, { creds, expiresAt: rc.expiration ?? Date.now() + 3_600_000 });
  return creds;
}

/** Drop every cached credential. Called on lockdown. */
export function flushCache(): number {
  const n = credCache.size;
  credCache.clear();
  return n;
}

/** One-line identity for approval prompts and audit: what this profile really is. */
export function describe(p: ResolvedProfile): string {
  return `${p.name} → ${p.accountId} ${p.roleName}`;
}

export interface DeviceCode {
  verificationUrl: string;
  userCode: string;
}

export interface LoginResult {
  refreshed: boolean;
  exitCode: number;
  message: string;
  expiresAt?: string;
}

const URL_IN_TEXT = /https:\/\/[^\s<>"']+/g;
const USER_CODE_IN_URL = /[?&]user_code=([A-Za-z0-9-]+)/i;
const USER_CODE_IN_TEXT = /\b[A-Z0-9]{4}-[A-Z0-9]{4}\b/;

const SIGNIN_HOST = /^[a-z0-9-]+\.signin\.aws$/;

function isSigninUrl(u: string): boolean {
  try {
    const parsed = new URL(u);
    return parsed.protocol === "https:" && !parsed.username && !parsed.password && SIGNIN_HOST.test(parsed.hostname);
  } catch {
    return false;
  }
}

export function parseDeviceCode(text: string): DeviceCode | null {
  const urls = [...new Set((text.match(URL_IN_TEXT) ?? []).map((u) => u.replace(/[).,;:]+$/, "")))];
  const verificationUrl =
    urls.find((u) => USER_CODE_IN_URL.test(u)) ??
    urls.find((u) => /device/i.test(u)) ??
    urls.find(isSigninUrl) ??
    (urls.length === 1 ? urls[0] : undefined);
  if (!verificationUrl) return null;
  const userCode =
    USER_CODE_IN_URL.exec(verificationUrl)?.[1] ?? USER_CODE_IN_TEXT.exec(text.replace(URL_IN_TEXT, " "))?.[0];
  if (!userCode) return null;
  return { verificationUrl, userCode };
}

export function redactDeviceCode(text: string): string {
  return text
    .replace(/https:\/\/[^\s<>"']*(?:device|user_code=|request_uri=|\.signin\.aws)[^\s<>"']*/gi, "[url redacted]")
    .replace(new RegExp(USER_CODE_IN_TEXT.source, "g"), "[code redacted]");
}

export function sessionExpiry(session: SsoSession): string | undefined {
  const entry = readSsoToken({ sessionName: session.name, startUrl: session.startUrl });
  if (!entry) return undefined;
  const at = new Date(entry.cache.expiresAt).getTime();
  return Number.isFinite(at) && at > Date.now() ? new Date(at).toISOString() : undefined;
}

const loginInFlight = new Map<string, Promise<LoginResult>>();

export function ssoLogin(session: SsoSession, onDeviceCode: (dc: DeviceCode) => Promise<void>): Promise<LoginResult> {
  const existing = loginInFlight.get(session.name);
  if (existing) return existing;
  const p = doLogin(session, onDeviceCode).finally(() => loginInFlight.delete(session.name));
  loginInFlight.set(session.name, p);
  return p;
}

function doLogin(session: SsoSession, onDeviceCode: (dc: DeviceCode) => Promise<void>): Promise<LoginResult> {
  return new Promise((resolve) => {
    const child = spawn(
      AWS_BIN,
      ["sso", "login", "--sso-session", session.name, "--use-device-code", "--no-browser"],
      {
        env: {
          PATH: process.env.PATH || "/usr/local/bin:/usr/bin:/bin",
          HOME: os.homedir(),
          AWS_CONFIG_FILE,
          PYTHONUNBUFFERED: "1",
        },
        stdio: ["ignore", "pipe", "pipe"],
      },
    );

    let out = "";
    let err = "";
    let notified = false;
    let deliveryError: string | undefined;
    let timedOut = false;
    let settled = false;

    const timer = setTimeout(() => {
      timedOut = true;
      child.kill("SIGKILL");
    }, AWS_LOGIN_TIMEOUT_MS);

    const finish = (result: LoginResult) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(result);
    };

    const scanForDeviceCode = () => {
      if (notified) return;
      const dc = parseDeviceCode(out + err);
      if (!dc) return;
      notified = true;
      onDeviceCode(dc).catch((e: unknown) => {
        deliveryError = e instanceof Error ? e.message : String(e);
        child.kill("SIGTERM");
      });
    };

    child.stdout.on("data", (b: Buffer) => {
      out += b.toString();
      scanForDeviceCode();
    });
    child.stderr.on("data", (b: Buffer) => {
      err += b.toString();
      scanForDeviceCode();
    });

    child.on("error", (e) =>
      finish({ refreshed: false, exitCode: -1, message: `AWS SSO '${session.name}' not refreshed — could not run ${AWS_BIN}: ${e.message}` }),
    );

    child.on("close", (code) => {
      const tail = redactDeviceCode(err.trim()).slice(-300);
      if (deliveryError) {
        finish({ refreshed: false, exitCode: code ?? -1, message: `AWS SSO '${session.name}' not refreshed — the device code could not be delivered: ${deliveryError}` });
        return;
      }
      if (timedOut) {
        finish({ refreshed: false, exitCode: code ?? -1, message: `AWS SSO '${session.name}' not refreshed — timed out after ${Math.round(AWS_LOGIN_TIMEOUT_MS / 60_000)}m waiting for the code to be entered.` });
        return;
      }
      if (code !== 0) {
        finish({ refreshed: false, exitCode: code ?? -1, message: `AWS SSO '${session.name}' not refreshed — aws sso login exited ${code}${tail ? `: ${tail}` : ""}` });
        return;
      }
      const expiresAt = sessionExpiry(session);
      if (!expiresAt) {
        finish({ refreshed: false, exitCode: 0, message: `AWS SSO '${session.name}' not refreshed — aws sso login exited 0 but no unexpired token is in the cache.` });
        return;
      }
      finish({ refreshed: true, exitCode: 0, expiresAt, message: `AWS SSO '${session.name}' refreshed, expires ${expiresAt}` });
    });
  });
}
