import { metaBuild } from "./build.js";

const BUILD = typeof document === "undefined" ? "" : metaBuild(document);
const BUILD_HEADER = "X-Broker-Web-Build";

let buildObserver = () => {};

export function observeBuildHeader(fn) {
  buildObserver = fn;
}

export class ApiError extends Error {
  constructor(status, message, data = null) {
    super(message);
    this.status = status;
    this.data = data;
  }
}

async function send(path, body, raw = null) {
  const stamp = BUILD === "" ? {} : { [BUILD_HEADER]: BUILD };
  let init;
  if (raw !== null) {
    init = { method: "POST", headers: { "X-Broker-Web": "1", "Content-Type": raw.type || "application/octet-stream", ...stamp }, body: raw.blob, signal: raw.signal };
  } else if (body === undefined) {
    init = { method: "GET", headers: stamp };
  } else {
    init = { method: "POST", headers: { "X-Broker-Web": "1", "Content-Type": "application/json", ...stamp }, body: JSON.stringify(body) };
  }
  let res;
  try {
    res = await fetch(path, init);
  } catch (err) {
    if (err && err.name === "AbortError") throw new ApiError(0, "cancelled");
    throw new ApiError(0, "cannot reach broker-web");
  }
  const serverBuild = res.headers && res.headers.get(BUILD_HEADER);
  if (serverBuild) buildObserver(serverBuild);
  return res;
}

async function failure(res) {
  let data = null;
  try {
    data = await res.json();
  } catch {
    data = null;
  }
  return new ApiError(res.status, (data && data.error) || res.statusText || "request failed", data);
}

export async function api(path, body) {
  const res = await send(path, body);
  if (!res.ok) throw await failure(res);
  try {
    return await res.json();
  } catch {
    return null;
  }
}

export async function apiUpload(path, blob, signal) {
  const res = await send(path, undefined, { blob, type: blob.type, signal });
  if (!res.ok) throw await failure(res);
  try {
    return await res.json();
  } catch {
    return null;
  }
}

export async function apiText(path) {
  const res = await send(path);
  if (!res.ok) throw await failure(res);
  return res.text();
}
