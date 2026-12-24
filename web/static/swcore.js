const TYPES = ["approval", "grant", "broker", "waiting", "alert", "devicecode", "ask", "queued", "test"];
const ID_PATTERN = /^[A-Za-z0-9_-]{1,32}$/;
const OPEN = { action: "open", title: "Open" };
const DENY = { action: "deny", title: "Deny" };
const ICON = "/icon-192.png";

export function parsePush(text) {
  let raw;
  try {
    raw = JSON.parse(text);
  } catch {
    return null;
  }
  if (!raw || typeof raw !== "object" || Array.isArray(raw) || !TYPES.includes(raw.t)) return null;
  const id = typeof raw.id === "string" && ID_PATTERN.test(raw.id) ? raw.id : "";
  const count = Number.isInteger(raw.n) && raw.n > 1 && raw.n <= 999 ? raw.n : 1;
  return { type: raw.t, id, count };
}

export function describePush(event) {
  const data = event ? { type: event.type, id: event.id, count: event.count } : { type: "", id: "", count: 1 };
  const base = { icon: ICON, data, actions: [OPEN] };
  switch (event && event.type) {
    case "approval":
      return {
        title: event.count > 1 ? "Approvals waiting" : "Approval waiting",
        options: {
          ...base,
          body: event.count > 1 ? `${event.count} requests need a decision. Open the app to review them.` : "A request needs a decision. Open the app to review it.",
          tag: "approval",
          renotify: true,
          actions: event.count === 1 && event.id !== "" ? [DENY, OPEN] : [OPEN],
        },
      };
    case "grant":
      return { title: "Grant expiring", options: { ...base, body: "A grant ends within 5 minutes.", tag: "grant" } };
    case "broker":
      return { title: "Broker disconnected", options: { ...base, body: "The approval broker has been unreachable for over a minute.", tag: "broker" } };
    case "waiting":
      return { title: "Session waiting", options: { ...base, body: "An agent session is waiting for input.", tag: "waiting" } };
    case "alert":
      return {
        title: event.count > 1 ? "Alerts from the agent" : "Alert from the agent",
        options: { ...base, body: event.count > 1 ? `${event.count} new alerts. Open the app to read them.` : "A new alert. Open the app to read it.", tag: "alert", renotify: true },
      };
    case "ask":
      return {
        title: event.id !== "" ? `Ask ${event.id} waiting` : "Ask waiting",
        options: { ...base, body: "A decision from a webhook is waiting. Open the app to read it.", tag: event.id !== "" ? `ask-${event.id}` : "ask", renotify: true, actions: event.id !== "" ? [DENY, OPEN] : [OPEN] },
      };
    case "queued":
      return {
        title: "Queued command waiting",
        options: { ...base, body: "A script queued a command for your decision. Open the app to review it.", tag: event.id !== "" ? `queued-${event.id}` : "queued", renotify: true },
      };
    case "devicecode":
      if (event.id.startsWith("gl")) {
        return { title: "gcloud login waiting", options: { ...base, body: "A sign-in link is waiting. Open the app to finish it.", tag: "devicecode", renotify: true } };
      }
      return { title: "AWS login waiting", options: { ...base, body: "A device code is waiting. Open the app to enter it.", tag: "devicecode", renotify: true } };
    case "test":
      return { title: "Test notification", options: { ...base, body: "Notifications work on this device.", tag: "test" } };
    default:
      return { title: "Broker notification", options: { ...base, body: "Open the app for details.", tag: "broker-unknown" } };
  }
}

export function notificationAction(action, data) {
  const type = data && typeof data.type === "string" ? data.type : "";
  const id = data && typeof data.id === "string" && ID_PATTERN.test(data.id) ? data.id : "";
  const count = data && Number.isInteger(data.count) ? data.count : 1;
  if (action === "deny" && type === "approval" && id !== "" && count === 1) return { kind: "deny", id };
  if (action === "deny" && type === "ask" && id !== "") return { kind: "denyAsk", id };
  return { kind: "open", id };
}

export async function denyFromNotification({ id, fetchFn }) {
  let snap;
  try {
    const res = await fetchFn("/api/state", { credentials: "same-origin", headers: { Accept: "application/json" } });
    if (!res.ok) return "open";
    snap = await res.json();
  } catch {
    return "open";
  }
  const pending = snap && Array.isArray(snap.pending) ? snap.pending : [];
  const req = pending.find((p) => String(p.id) === id);
  if (!req || typeof req.fingerprint !== "string" || req.fingerprint === "") return "open";
  try {
    const res = await fetchFn("/api/deny", {
      method: "POST",
      credentials: "same-origin",
      headers: { "X-Broker-Web": "1", "Content-Type": "application/json" },
      body: JSON.stringify({ id: req.id, fingerprint: req.fingerprint }),
    });
    return res.ok ? "denied" : "open";
  } catch {
    return "open";
  }
}

export async function denyAskFromNotification({ id, fetchFn }) {
  try {
    const res = await fetchFn("/api/asks/deny", {
      method: "POST",
      credentials: "same-origin",
      headers: { "X-Broker-Web": "1", "Content-Type": "application/json" },
      body: JSON.stringify({ id }),
    });
    return res.ok ? "denied" : "open";
  } catch {
    return "open";
  }
}

export async function focusOrOpen({ clientsApi, id }) {
  const windows = await clientsApi.matchAll({ type: "window", includeUncontrolled: true });
  for (const client of windows) {
    try {
      await client.focus();
      client.postMessage({ type: "select", id });
      return "focused";
    } catch {
      continue;
    }
  }
  await clientsApi.openWindow(id === "" ? "/" : `/?select=${encodeURIComponent(id)}`);
  return "opened";
}
