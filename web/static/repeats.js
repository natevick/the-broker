import { relTime } from "./lib.js";

export const REPEAT_DAYS = 7;
export const REPEAT_DURATION = "8h";
export const ADVICE_NOTE = "advice only — nothing auto-approves on Jev's answer";

export function repeatChip(g) {
  if (g.autoNow) return { text: "auto now", cls: "ok" };
  return { text: g.refusal ? `asks: ${g.refusal}` : "asks", cls: "dim" };
}

export function adviceChip(advice) {
  if (!advice) return null;
  const cls = advice.choice === "read-only" ? "ok" : advice.choice === "unsure" ? "warn" : "bad";
  return { text: `Jev: ${advice.choice} · ${advice.p.toFixed(2)}`, cls };
}

export function adviceDetail(advice) {
  return advice ? `probability ${advice.p.toFixed(2)} · confidence ${advice.confidence.toFixed(2)}` : "";
}

export function lastText(lastAt, nowMs) {
  const rel = relTime(lastAt, nowMs);
  if (rel === "") return "";
  return rel === "now" ? "last just now" : `last ${rel} ago`;
}

export function breakdownText(g) {
  return [
    g.approved > 0 ? `${g.approved} approved` : "",
    g.denied > 0 ? `${g.denied} denied` : "",
    g.timedOut > 0 ? `${g.timedOut} timed out` : "",
  ]
    .filter((part) => part !== "")
    .join(" · ");
}

export function repeatRow(g, nowMs) {
  const last = lastText(g.lastAt, nowMs);
  const counts = [breakdownText(g), last].filter((part) => part !== "").join(" · ");
  return {
    shape: g.shape,
    count: `${g.count}×`,
    counts,
    chip: repeatChip(g),
    advice: adviceChip(g.advice),
    command: `"${g.latest || g.command}"`,
    label: `${g.shape}, asked ${g.count} times${last ? `, ${last}` : ""}, ${g.autoNow ? "would auto-approve now" : "would still ask"}`,
  };
}

export function repeatSummary(data) {
  if (!data) return "";
  const shapes = data.groups.length;
  return `${data.total} decided ask${data.total === 1 ? "" : "s"} in ${data.days} days · ${shapes} shape${shapes === 1 ? "" : "s"}`;
}

export function actsOnText(g) {
  if (!g.command) return "";
  return `Grant and Jev use the most asked one, ${g.argvCount}×${g.latest && g.latest !== g.command ? "; the latest differs" : ""}`;
}

export function windowText(g, nowMs) {
  const first = relTime(g.firstAt, nowMs);
  const last = relTime(g.lastAt, nowMs);
  if (first === "" || last === "") return "";
  const ago = (rel) => (rel === "now" ? "just now" : `${rel} ago`);
  return first === last ? ago(first) : `first ${ago(first)} · last ${ago(last)}`;
}

export function grantEditorFor(g) {
  return {
    pattern: g.prefill,
    prefill: g.prefill,
    prefillNote: g.prefillNote,
    duration: REPEAT_DURATION,
    creds: g.creds.join(", "),
    profile: g.profile,
    awsProfile: g.awsProfile,
    title: `Grant for ${g.shape}`,
  };
}

export function repeatActions(g, advisor) {
  return {
    grant: g.grantable,
    advise: Boolean(advisor) && !g.autoNow && g.argv.length > 0,
  };
}

export function moveRepeat(index, step, count) {
  if (count === 0) return 0;
  return Math.min(count - 1, Math.max(0, index + step));
}

export function keepSelection(groups, shape) {
  const at = groups.findIndex((g) => g.shape === shape);
  return at < 0 ? 0 : at;
}
