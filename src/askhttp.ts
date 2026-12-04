import { ASK_ID_RE, type AskFiler, type AskStore } from "./asks.js";

export interface AskHttpResult {
  status: number;
  body: unknown;
}

const ASK_PATH = /^\/ask(?:\/([^/?#]*))?$/;

export function isAskRoute(method: string | undefined, url: string | undefined): boolean {
  const m = ASK_PATH.exec(url ?? "");
  return !!m && (m[1] === undefined ? method === "POST" : method === "GET");
}

export function handleAsk(store: AskStore, url: string, filer: () => Promise<AskFiler | undefined>, body: () => Promise<string>): Promise<AskHttpResult> {
  const id = ASK_PATH.exec(url)?.[1];
  return id === undefined ? fileAsk(store, filer, body) : Promise.resolve(showAsk(store, id));
}

async function fileAsk(store: AskStore, filer: () => Promise<AskFiler | undefined>, body: () => Promise<string>): Promise<AskHttpResult> {
  const who = await filer();
  if (!who) return { status: 403, body: { error: "could not identify the caller" } };
  let input: unknown;
  try { input = JSON.parse(await body()); } catch { return { status: 400, body: { error: "ask must be JSON" } }; }
  const res = store.submit(input, who);
  if (!res.ok) return { status: res.status, body: { error: res.error } };
  return { status: 201, body: { id: res.id, ...(res.superseded ? { superseded: res.superseded } : {}) } };
}

function showAsk(store: AskStore, id: string): AskHttpResult {
  if (!ASK_ID_RE.test(id)) return { status: 400, body: { error: "id must be a 4-character ask id" } };
  const ask = store.get(id);
  return ask ? { status: 200, body: ask } : { status: 404, body: { error: "ask not found" } };
}
