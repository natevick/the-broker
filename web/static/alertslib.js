import { relTime } from "./lib.js";

export function keepFocus(focused, paint, lost) {
  const field = focused();
  paint();
  if (!field) return;
  field.focus();
  if (focused() !== field) lost();
}

export function alertsBadge(snap) {
  if (!snap || !snap.alerts) return 0;
  return snap.alerts.unread + (Array.isArray(snap.deviceCodes) ? snap.deviceCodes.length : 0);
}

export function alertsChipLabel(label, unread) {
  return unread > 0 ? `${label} · ${unread}` : label;
}

export function codeExpiryText(expiresAt, nowMs) {
  const left = Math.floor((expiresAt - nowMs) / 1000);
  if (!Number.isFinite(left) || left <= 0) return "expired";
  if (left < 60) return `expires in ${left}s`;
  return `expires in ${Math.ceil(left / 60)}m`;
}

export function alertSessionText(a) {
  const name = a.session === "" ? "unknown caller" : a.session;
  const mark = a.status === "verified" ? "✓" : a.status === "mismatch" ? "✗" : "?";
  return `${name} ${mark}`;
}

export function alertSessionTone(a) {
  return a.status === "verified" ? "ok" : a.status === "mismatch" ? "bad" : "warn";
}

export function alertAgeText(at, nowMs) {
  const rel = relTime(at, nowMs);
  return rel === "" ? "" : rel === "now" ? "just now" : `${rel} ago`;
}

export function newestFirst(items) {
  return items.slice().reverse();
}
