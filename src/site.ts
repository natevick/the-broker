// Site-specific names the read classifier needs: the 1Password profile that
// holds the work tools' credentials, and the Fly apps a flyio read may name.
// They live in config/site.json (kept out of the public copy; see
// config/site.example.json) or the file BROKER_SITE_CONFIG names. With no
// file, the work profile is unset and no Fly app is allowed, so those reads
// are never auto-approved: the classifier fails closed.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export interface Site {
  /** The profile crunchy, badger, flyio and gh's work reads run under, or null. */
  workProfile: string | null;
  /** The Fly apps a flyio read may pin with -a/--app. */
  flyApps: readonly string[];
  /** The file the names came from, or null when there was none. */
  source: string | null;
}

const NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;

export function loadSite(file: string): Site {
  let raw: string;
  try {
    raw = fs.readFileSync(file, "utf8");
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "ENOENT") return { workProfile: null, flyApps: [], source: null };
    throw new Error(`${file}: ${(err as Error).message}`);
  }
  let data: unknown;
  try {
    data = JSON.parse(raw);
  } catch (err) {
    throw new Error(`${file}: ${(err as Error).message}`);
  }
  if (typeof data !== "object" || data === null || Array.isArray(data)) throw new Error(`${file}: expected an object`);
  const { workProfile, flyApps } = data as Record<string, unknown>;
  if (typeof workProfile !== "string" || !NAME.test(workProfile)) throw new Error(`${file}: workProfile must be a lowercase name`);
  if (!Array.isArray(flyApps) || !flyApps.every((a) => typeof a === "string" && NAME.test(a))) throw new Error(`${file}: flyApps must be a list of lowercase names`);
  return { workProfile, flyApps: [...flyApps], source: file };
}

const DEFAULT = path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "config", "site.json");
export const SITE_PATH = process.env.BROKER_SITE_CONFIG || DEFAULT;
export const SITE: Site = loadSite(SITE_PATH);

/** One startup line, so a deploy that misses config/ is visible in the log. */
export function siteSummary(site: Site = SITE, file: string = SITE_PATH): string {
  if (site.source === null) return `site: no ${file}; no work profile or Fly app is trusted for auto-reads`;
  return `site: ${file} (work profile ${site.workProfile}, Fly apps ${site.flyApps.join(", ") || "none"})`;
}
