import { api } from "./api.js";
import { h } from "./dom.js";
import { SW_READY_MS, b64urlToBytes, pushPhase, withTimeout } from "./lib.js";

function supported() {
  return "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
}

function iosDevice() {
  return /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
}

function standalone() {
  return navigator.standalone === true || window.matchMedia("(display-mode: standalone)").matches;
}

function workerReady() {
  return withTimeout(navigator.serviceWorker.ready, SW_READY_MS);
}

async function localSubscription() {
  const reg = await workerReady();
  return reg.pushManager.getSubscription();
}

export async function pushEnvironment() {
  const env = { supported: supported(), ios: iosDevice(), standalone: standalone(), permission: "default", serverEnabled: false, subscribed: false, swFailed: false };
  if (!env.supported) return env;
  env.permission = Notification.permission;
  const server = await api("/api/push/status");
  env.serverEnabled = server.enabled;
  try {
    env.subscribed = server.subscribed && (await localSubscription()) !== null;
  } catch {
    env.swFailed = true;
  }
  return env;
}

async function forgetSubscription(sub) {
  await api("/api/push/unsubscribe", { endpoint: sub.endpoint }).catch(() => null);
  await sub.unsubscribe();
}

export async function enablePush() {
  const permission = await Notification.requestPermission();
  if (permission !== "granted") throw new Error("Notifications are blocked for this site. Allow them in the browser settings.");
  const status = await api("/api/push/status");
  if (!status.enabled) throw new Error("Push is not enabled on the server.");
  const reg = await workerReady().catch(() => {
    throw new Error("This browser cannot receive push notifications: its service worker did not start.");
  });
  const existing = await reg.pushManager.getSubscription();
  if (existing) await forgetSubscription(existing);
  const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64urlToBytes(status.publicKey) });
  const json = sub.toJSON();
  try {
    await api("/api/push/subscribe", { endpoint: json.endpoint, keys: { p256dh: json.keys.p256dh, auth: json.keys.auth } });
  } catch (err) {
    await sub.unsubscribe().catch(() => null);
    throw err;
  }
}

export async function disablePush() {
  const sub = await localSubscription();
  if (sub) await forgetSubscription(sub);
}

export function sendTestPush() {
  return api("/api/push/test", {});
}

export function pushSection(run, changed) {
  const status = h("p", { class: "dim", role: "status", text: "Checking notifications…" });
  const button = (label, work, after) =>
    h("button", {
      class: "btn",
      type: "button",
      text: label,
      disabled: true,
      onclick: async (event) => {
        event.currentTarget.disabled = true;
        await run(work());
        if (after) after();
        await refresh();
        if (changed) changed();
      },
    });
  const enable = button("Enable", enablePush);
  const disable = button("Disable", disablePush);
  const test = button("Send test", sendTestPush);
  const note = h("p", { class: "dim", text: "Notifications never contain commands. They say that something is waiting; open the app to see what." });
  const box = h("section", { class: "editor", "aria-label": "Notifications" }, h("h3", { text: "[notifications]" }), status, h("div", { class: "row-actions" }, enable, disable, test), note);
  async function refresh() {
    const env = await run(pushEnvironment());
    if (!env) {
      status.textContent = "Could not read the notification state.";
      return;
    }
    const phase = pushPhase(env);
    status.textContent = phase.text;
    enable.disabled = !phase.canEnable;
    disable.disabled = !phase.canDisable;
    test.disabled = !phase.canDisable;
  }
  refresh();
  return box;
}
