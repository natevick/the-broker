import * as fs from "node:fs";
import type { Socket } from "node:net";
import type { AskFiler } from "./asks.js";
import { readPeerCred, type PeerCred } from "./session.js";

export const ASK_FILER_UNITS_DEFAULT = "/system.slice/agent-webhooks.service";

export function cgroupUnit(raw: string): string | undefined {
  const line = raw.split("\n").find((l) => l.startsWith("0::"));
  const unit = line?.slice(3).trim();
  return unit && unit.startsWith("/") ? unit : undefined;
}

export interface AskFilerDeps {
  peerCred?: (sock: Socket | undefined | null) => Promise<PeerCred | undefined>;
  readCgroup?: (pid: number) => string;
}

export async function resolveFiler(sock: Socket | undefined | null, deps: AskFilerDeps = {}): Promise<AskFiler | undefined> {
  const cred = await (deps.peerCred ?? readPeerCred)(sock);
  if (!cred) return undefined;
  try {
    const unit = cgroupUnit((deps.readCgroup ?? ((pid) => fs.readFileSync(`/proc/${pid}/cgroup`, "utf-8")))(cred.pid));
    return unit ? { unit, pid: cred.pid } : undefined;
  } catch {
    return undefined;
  }
}

export function askFilerUnits(env: string | undefined): string[] {
  return (env ?? ASK_FILER_UNITS_DEFAULT).split(",").map((u) => u.trim()).filter(Boolean);
}
