import { describePush, denyAskFromNotification, denyFromNotification, focusOrOpen, notificationAction, parsePush } from "/swcore.js";

const CACHE = "broker-web-static-v31";
const ASSETS = [
  "/",
  "/app.js",
  "/asks.js",
  "/alertslib.js",
  "/alertsend.js",
  "/alertsendsheet.js",
  "/alertsscreen.js",
  "/api.js",
  "/build.js",
  "/chat.js",
  "/chatlib.js",
  "/dom.js",
  "/docklib.js",
  "/grantform.js",
  "/grantsheet.js",
  "/historylib.js",
  "/lib.js",
  "/newsession.js",
  "/newsessionsheet.js",
  "/passkey.js",
  "/paste.js",
  "/push.js",
  "/queued.js",
  "/repeats.js",
  "/repeatscreen.js",
  "/screens.js",
  "/sheet.js",
  "/swcore.js",
  "/termhistory.js",
  "/termlib.js",
  "/upload.js",
  "/uploadlib.js",
  "/views.js",
  "/viewport.js",
  "/wheellib.js",
  "/style.css",
  "/vendor/xterm.css",
  "/manifest.webmanifest",
  "/icon.svg",
  "/mark.svg",
  "/icons.svg",
  "/icon-192.png",
  "/icon-512.png",
  "/apple-touch-icon.png",
];

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(CACHE).then((cache) => cache.addAll(ASSETS)).then(() => self.skipWaiting()));
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim()),
  );
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  const url = new URL(req.url);
  if (req.method !== "GET" || url.origin !== self.location.origin || !ASSETS.includes(url.pathname)) return;
  event.respondWith(
    fetch(req)
      .then((res) => {
        if (res.ok) {
          const copy = res.clone();
          caches.open(CACHE).then((cache) => cache.put(req, copy));
        }
        return res;
      })
      .catch(() => caches.match(req)),
  );
});

self.addEventListener("push", (event) => {
  const { title, options } = describePush(parsePush(event.data ? event.data.text() : ""));
  event.waitUntil(self.registration.showNotification(title, options));
});

async function handleClick(act) {
  if (act.kind === "deny") {
    const outcome = await denyFromNotification({ id: act.id, fetchFn: (url, init) => fetch(url, init) });
    if (outcome === "denied") {
      await self.registration.showNotification("Request denied", { body: "Denied from the notification.", tag: "approval", icon: "/icon-192.png" });
      return;
    }
  }
  if (act.kind === "denyAsk") {
    const outcome = await denyAskFromNotification({ id: act.id, fetchFn: (url, init) => fetch(url, init) });
    if (outcome === "denied") {
      await self.registration.showNotification("Ask denied", { body: "Denied from the notification.", tag: `ask-${act.id}`, icon: "/icon-192.png" });
      return;
    }
  }
  await focusOrOpen({ clientsApi: self.clients, id: act.id });
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  event.waitUntil(handleClick(notificationAction(event.action, event.notification.data)));
});
