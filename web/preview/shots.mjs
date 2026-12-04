import { spawn } from "node:child_process";
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const cache = process.env.BROKER_WEB_PREVIEW_CACHE || join(homedir(), ".cache", "broker-web-preview");
const chromeBin = process.env.CHROME_BIN || "/usr/bin/google-chrome";
const profile = join(cache, "chrome");
const SETTLE_MS = 350;
const TERMINAL_MS = 1500;
const STEP_TIMEOUT_MS = 15000;
const SERVER_TIMEOUT_MS = 180000;
const STOP_TIMEOUT_MS = 8000;

// Each viewport runs a plan: groups of steps, in order. The approvals the
// server starts with are emptied by the end of "app", so groups that want a
// dock or a pending request come before it and groups that want a quiet screen
// (chat, the terminal's key bar) come after.
const VIEWPORTS = {
  phone: { width: 390, height: 844, deviceScaleFactor: 3, mobile: true, touch: true, wide: false, plan: ["lock", "dock", "app", "chat", "terminal"] },
  desktop: { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false, touch: false, wide: true, plan: ["lock", "dock", "app", "chat", "terminal"] },
  phone360: { width: 360, height: 740, deviceScaleFactor: 3, mobile: true, touch: true, wide: false, plan: ["dock", "narrow"] },
  "phone-nochat": { width: 390, height: 844, deviceScaleFactor: 3, mobile: true, touch: true, wide: false, env: { BROKER_WEB_PREVIEW_CHAT: "off" }, plan: ["nochat"] },
};
const PHONE_UA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1";
const APP_SHOTS = [
  "lock",
  "approvals",
  "approvals-detail",
  "sessions",
  "sessions-detail",
  "sessions-new",
  "terminal",
  "terminal-history",
  "grants",
  "grants-detail",
  "activity",
  "activity-repeats",
  "activity-alerts",
  "alerts-send",
  "alerts-new",
  "settings",
  "settings-bypass",
  "settings-bypass-confirm",
  "settings-bypass-on",
  "settings-lockdown",
  "approvals-empty",
];
const PLAN_SHOTS = {
  lock: ["lock"],
  dock: ["dock-activity", "dock-open", "dock-bottom", "dock-safe-area", "more-sheet", "chat-dock"],
  app: APP_SHOTS.filter((label) => label !== "lock"),
  chat: ["chat-list", "chat-answer", "chat-answer-table", "chat-attachments", "chat-running", "chat-error", "chat-empty", "chat-composer-chips", "chat-list-empty"],
  terminal: ["terminal-input", "terminal-paste-sheet"],
  narrow: ["approvals", "sessions", "activity", "activity-alerts", "alerts-send", "alerts-new", "chat-list", "chat-answer", "chat-answer-table", "chat-attachments", "chat-composer-chips", "grants", "settings"],
  nochat: ["approvals", "settings"],
};

// SHOTS_VIEWPORTS=phone,phone360 and SHOTS_GROUPS=dock,chat narrow a run to
// what is being worked on; unset, every viewport runs its whole plan.
const only = (name) => (process.env[name] || "").split(",").filter(Boolean);
const selected = () => Object.entries(VIEWPORTS).filter(([name]) => only("SHOTS_VIEWPORTS").length === 0 || only("SHOTS_VIEWPORTS").includes(name));
const planOf = (vp) => vp.plan.filter((group) => only("SHOTS_GROUPS").length === 0 || only("SHOTS_GROUPS").includes(group));

const NO_WEBGL = `const getContext = HTMLCanvasElement.prototype.getContext; HTMLCanvasElement.prototype.getContext = function (kind, ...rest) { return /^(experimental-)?webgl/.test(kind) ? null : getContext.call(this, kind, ...rest); };`;
const sleep = (ms) => new Promise((done) => setTimeout(done, ms));

class Cdp {
  constructor(child) {
    this.out = child.stdio[3];
    this.next = 1;
    this.pending = new Map();
    this.listeners = new Set();
    let buf = "";
    child.stdio[4].on("data", (chunk) => {
      buf += chunk.toString("utf8");
      for (let end = buf.indexOf("\0"); end >= 0; end = buf.indexOf("\0")) {
        const msg = JSON.parse(buf.slice(0, end));
        buf = buf.slice(end + 1);
        this.dispatch(msg);
      }
    });
  }

  dispatch(msg) {
    if (msg.id === undefined) {
      for (const fn of this.listeners) fn(msg);
      return;
    }
    const slot = this.pending.get(msg.id);
    if (!slot) return;
    this.pending.delete(msg.id);
    if (msg.error) slot.reject(new Error(`${slot.method}: ${msg.error.message}`));
    else slot.resolve(msg.result);
  }

  send(method, params = {}, sessionId) {
    const id = this.next++;
    const frame = { id, method, params };
    if (sessionId) frame.sessionId = sessionId;
    return new Promise((resolveSend, reject) => {
      this.pending.set(id, { resolve: resolveSend, reject, method });
      this.out.write(`${JSON.stringify(frame)}\0`);
    });
  }

  on(fn) {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }
}

class Page {
  constructor(cdp, sessionId, name, vp, problems) {
    this.cdp = cdp;
    this.sessionId = sessionId;
    this.name = name;
    this.vp = vp;
    this.problems = problems;
    this.step = "start";
    this.allow = [];
    this.requests = new Map();
    this.stop = cdp.on((msg) => {
      if (msg.sessionId === sessionId) this.observe(msg);
    });
  }

  report(kind, detail) {
    if (this.allow.some((re) => re.test(`${kind}: ${detail}`))) return;
    this.problems.push(`${this.name} [${this.step}] ${kind}: ${detail}`);
  }

  observe({ method, params }) {
    switch (method) {
      case "Runtime.exceptionThrown":
        this.report("js exception", params.exceptionDetails.exception?.description || params.exceptionDetails.text);
        break;
      case "Runtime.consoleAPICalled":
        if (params.type === "error") this.report("console.error", params.args.map((a) => a.value ?? a.description ?? "").join(" "));
        break;
      case "Log.entryAdded":
        if (params.entry.level === "error") this.report("log error", `${params.entry.text} ${params.entry.url || ""}`.trim());
        break;
      case "Network.requestWillBeSent":
        this.requests.set(params.requestId, params.request.url);
        break;
      case "Network.responseReceived":
        if (params.response.status >= 400) this.report("failed request", `${params.response.status} ${params.response.url}`);
        break;
      case "Network.loadingFailed":
        if (!params.canceled) this.report("failed request", `${params.errorText} ${this.requests.get(params.requestId) || ""}`.trim());
        break;
    }
  }

  send(method, params) {
    return this.cdp.send(method, params, this.sessionId);
  }

  async eval(expression) {
    const res = await this.send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (res.exceptionDetails) throw new Error(`eval failed: ${res.exceptionDetails.exception?.description || res.exceptionDetails.text}: ${expression}`);
    return res.result.value;
  }

  async waitFor(expression, what) {
    const deadline = Date.now() + STEP_TIMEOUT_MS;
    let lastError = "";
    while (Date.now() < deadline) {
      try {
        if (await this.eval(`Boolean(${expression})`)) return;
      } catch (err) {
        lastError = err.message;
      }
      await sleep(100);
    }
    throw new Error(`${this.name} [${this.step}] timed out waiting for ${what || expression}${lastError ? ` (${lastError})` : ""}`);
  }

  async click(selector, { text, nth = 0 } = {}) {
    const matches = text ? `el.textContent.includes(${JSON.stringify(text)})` : "true";
    const pick = `[...document.querySelectorAll(${JSON.stringify(selector)})].filter((el) => ${matches})[${nth}]`;
    await this.waitFor(pick, `${selector}${text ? ` "${text}"` : ""}`);
    await this.eval(`${pick}.click()`);
    await sleep(SETTLE_MS);
  }

  async tab(label) {
    if (this.vp.wide) return this.click("#tabrow .tab", { text: label });
    const direct = `[...document.querySelectorAll("#nav .nav-item")].some((el) => el.textContent.includes(${JSON.stringify(label)}))`;
    if (await this.eval(direct)) return this.click("#nav .nav-item", { text: label });
    await this.click("#nav .nav-item.more");
    await this.waitFor(`document.querySelector("dialog[open]")`, "the More sheet");
    await this.click("dialog[open] button", { text: label });
  }

  async closeSheet() {
    await this.eval(`document.querySelector("dialog[open]").close()`);
    await this.waitFor(`!document.querySelector("dialog[open]")`, "the sheet to close");
    await sleep(SETTLE_MS);
  }

  // Touch targets under 44px, listed once per element shape as NOTE lines.
  async auditTargets(label) {
    const small = await this.eval(`(() => {
      const out = [];
      for (const el of document.querySelectorAll("button, a[href], input:not([type=hidden]), select, textarea, summary, [role=button]")) {
        if (el.closest("[hidden], [inert]") || el.closest("dialog:not([open])")) continue;
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0 || r.bottom < 0 || r.top > innerHeight) continue;
        if (r.height < 43.5 || r.width < 43.5) out.push((el.id ? "#" + el.id : el.tagName.toLowerCase() + (el.className && typeof el.className === "string" ? "." + el.className.trim().split(/\\s+/).join(".") : "")) + " " + Math.round(r.width) + "x" + Math.round(r.height));
      }
      return [...new Set(out)];
    })()`);
    this.seen ??= new Set();
    for (const item of small) {
      if (this.seen.has(item)) continue;
      this.seen.add(item);
      console.log(`NOTE ${this.name} [${label}] under 44px: ${item}`);
    }
  }

  async shot(dir, label) {
    await this.waitFor(`document.getElementById("flash").textContent === ""`, "the toast to clear");
    await this.eval("document.fonts.ready.then(() => true)");
    await sleep(SETTLE_MS);
    const sideways = await this.eval("document.documentElement.scrollWidth - window.innerWidth");
    if (sideways > 1) this.report("page scrolls sideways", `${sideways}px wider than the screen in ${label}`);
    if (this.vp.touch) await this.auditTargets(label);
    const { data } = await this.send("Page.captureScreenshot", { format: "png", fromSurface: true });
    const file = `${this.name}-${label}.png`;
    writeFileSync(join(dir, file), Buffer.from(data, "base64"));
    return file;
  }
}

async function withPage(cdp, name, vp, problems, run) {
  const { browserContextId } = await cdp.send("Target.createBrowserContext", { disposeOnDetach: true });
  const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank", browserContextId });
  const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
  const page = new Page(cdp, sessionId, name, vp, problems);
  try {
    for (const domain of ["Page", "Runtime", "Log", "Network"]) await page.send(`${domain}.enable`);
    await page.send("Emulation.setDeviceMetricsOverride", { width: vp.width, height: vp.height, deviceScaleFactor: vp.deviceScaleFactor, mobile: vp.mobile });
    await page.send("Page.addScriptToEvaluateOnNewDocument", { source: NO_WEBGL });
    if (vp.touch) await page.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
    if (vp.mobile) await page.send("Emulation.setUserAgentOverride", { userAgent: PHONE_UA });
    await run(page);
  } finally {
    page.stop();
    await cdp.send("Target.disposeBrowserContext", { browserContextId });
  }
}

async function lockShots(page, base, dir, made) {
  page.step = "lock";
  await page.send("Page.navigate", { url: `${base}/` });
  await page.waitFor(`!document.getElementById("lockscreen").hidden`, "the lock screen");
  made.push(await page.shot(dir, "lock"));
}

async function confirmSheet(page, label) {
  await page.waitFor(`document.querySelector("dialog[open]")`, `the ${label} confirmation`);
  await page.click("dialog[open] button", { text: label });
  await page.waitFor(`!document.querySelector("dialog[open]")`, "the confirmation to close");
}

async function unlock(page, base, pending = true) {
  page.step = "unlock";
  await page.send("Page.navigate", { url: `${base}/__preview/unlock` });
  await page.waitFor(`!document.getElementById("app").hidden${pending ? ` && document.querySelector(".card.req, .mini.req")` : ""}`, "the unlocked approvals screen");
  const wide = await page.eval(`window.matchMedia("(min-width: 1024px)").matches`);
  if (wide !== page.vp.wide) throw new Error(`${page.name}: layout is ${wide ? "wide" : "narrow"}, expected ${page.vp.wide ? "wide" : "narrow"}`);
}

async function alertActionShots(page, shot) {
  page.step = "alerts-send";
  await page.click('#panel .alert[data-alert="al-3"] .btn', { text: "Send to session" });
  await page.waitFor(`document.querySelector("dialog[open] .srow.target")`, "the send sheet");
  await shot("alerts-send");
  await page.closeSheet();
  page.step = "alerts-new";
  await page.click('#panel .alert[data-alert="al-3"] .btn', { text: "New session" });
  await page.waitFor(`document.querySelector("dialog[open] textarea")`, "the new session sheet");
  await shot("alerts-new");
  await page.closeSheet();
}

async function appShots(page, base, dir, made) {
  const shot = async (label) => made.push(await page.shot(dir, label));
  const step = (label) => {
    page.step = label;
  };

  await unlock(page, base);

  step("approvals");
  await shot("approvals");

  step("approvals-detail");
  await page.click('button[aria-label^="More actions for request"]');
  await page.waitFor(`document.querySelector("dialog[open]")`, "the request sheet");
  await shot("approvals-detail");
  await page.closeSheet();

  step("sessions");
  await page.tab("Sessions");
  await page.waitFor(`document.querySelector(".srow-wrap")`, "session rows");
  await shot("sessions");

  step("sessions-detail");
  await page.click(".srow-wrap .info", { nth: 1 });
  await page.waitFor(`document.querySelector("dialog[open]")`, "the session sheet");
  await shot("sessions-detail");
  await page.closeSheet();

  step("sessions-new");
  await page.click("#panel .btn.primary", { text: "New" });
  await page.waitFor(`document.querySelector("dialog[open]")`, "the new session sheet");
  await shot("sessions-new");
  await page.closeSheet();

  step("terminal");
  await page.click(".srow", { text: "webhooks" });
  await page.waitFor(`document.querySelector(".term-screen .xterm")`, "the terminal");
  await sleep(TERMINAL_MS);
  await shot("terminal");

  step("terminal-history");
  await page.click(".term-head button", { text: "History" });
  await sleep(TERMINAL_MS);
  await shot("terminal-history");
  await page.eval(`document.querySelector('.term-head button[aria-label="Close terminal"]').click()`);
  await page.waitFor(`!document.querySelector(".term-screen")`, "the terminal to close");

  step("grants");
  await page.tab("Grants");
  await page.waitFor(`document.querySelector(".grant-row")`, "grant rows");
  await shot("grants");

  step("grants-detail");
  await page.click(".grant-row");
  await page.waitFor(`document.querySelector("dialog[open]")`, "the grant sheet");
  await shot("grants-detail");
  await page.closeSheet();

  step("activity");
  await page.tab("Activity");
  await page.waitFor(`document.querySelector(".entry")`, "activity entries");
  await shot("activity");

  step("activity-repeats");
  await page.click(".filters .chipbtn", { text: "Repeats" });
  await page.waitFor(`document.querySelector("#panel .rlist")`, "repeat groups");
  await shot("activity-repeats");

  step("activity-alerts");
  await page.click(".filters .chipbtn", { text: "Alerts" });
  await page.waitFor(`document.querySelector("#panel .alerts")`, "alerts");
  await shot("activity-alerts");
  await alertActionShots(page, shot);

  step("settings");
  await page.tab("Settings");
  await page.waitFor(`document.querySelector(".seg")`, "the mode control");
  await shot("settings");

  step("settings-bypass");
  await page.click(".seg .mode-bypass");
  await page.waitFor(`!document.querySelector(".bypass-box").hidden`, "the bypass options");
  await shot("settings-bypass");
  await page.click(".bypass-box .btn.deny");
  await page.waitFor(`document.querySelector("dialog[open]")`, "the bypass confirmation");
  await shot("settings-bypass-confirm");
  await confirmSheet(page, "Start bypass");
  await page.waitFor(`document.querySelector(".seg .mode-bypass[aria-pressed=true]")`, "bypass mode");
  await shot("settings-bypass-on");

  step("settings-lockdown");
  await page.click(".seg .mode-lockdown");
  await page.waitFor(`document.querySelector(".seg .mode-lockdown[aria-pressed=true]")`, "lockdown mode");
  await shot("settings-lockdown");
  await page.click(".seg .mode-normal");
  await confirmSheet(page, "Set normal");
  await page.waitFor(`document.querySelector(".seg .mode-normal[aria-pressed=true]")`, "normal mode");

  step("approvals-empty");
  await page.eval(`fetch("/__preview/empty").then((res) => res.status)`);
  await page.tab("Approvals");
  await page.waitFor(`document.querySelector("#panel .queue .ptitle").textContent.includes("Nothing waiting")`, "the empty approvals screen");
  await shot("approvals-empty");
}

// The dock is the strip of pending approvals shown over every tab but
// Approvals. Activity is the longest list, so it shows whether the last rows
// stay reachable above the dock.
async function dockShots(page, base, dir, made, skipped) {
  const shot = async (label) => made.push(await page.shot(dir, label));
  await unlock(page, base);

  page.step = "dock-activity";
  await page.tab("Activity");
  await page.waitFor(`document.querySelector(".entry") && document.querySelector("#dock .card, #dock .dock-bar")`, "the dock over Activity");
  await shot("dock-activity");

  page.step = "dock-open";
  if (await page.eval(`Boolean(document.querySelector("#dock .dock-bar"))`)) await page.click("#dock .dock-bar");
  await shot("dock-open");
  if (await page.eval(`Boolean(document.querySelector("#dock .dock-collapse"))`)) await page.click("#dock .dock-collapse");

  page.step = "dock-bottom";
  await page.eval(`window.scrollTo(0, document.documentElement.scrollHeight)`);
  await sleep(SETTLE_MS);
  await shot("dock-bottom");
  await page.eval(`window.scrollTo(0, 0)`);

  // A phone with a home indicator reserves 34px at the bottom: the nav, the dock
  // and the last list row must all sit above it.
  page.step = "dock-safe-area";
  if (page.vp.mobile) {
    try {
      await page.send("Emulation.setSafeAreaInsetsOverride", { insets: { top: 0, left: 0, bottom: 34, right: 0 } });
      await sleep(SETTLE_MS);
      await page.eval(`window.scrollTo(0, document.documentElement.scrollHeight)`);
      await sleep(SETTLE_MS);
      await shot("dock-safe-area");
    } finally {
      await page.send("Emulation.setSafeAreaInsetsOverride", { insets: { top: 0, left: 0, bottom: 0, right: 0 } });
      await page.eval(`window.scrollTo(0, 0)`);
    }
  } else skipped.push(`${page.name}-dock-safe-area`);

  page.step = "more-sheet";
  if (await page.eval(`Boolean(document.querySelector("#nav .nav-item.more"))`)) {
    await page.click("#nav .nav-item.more");
    await page.waitFor(`document.querySelector("dialog[open]")`, "the More sheet");
    await shot("more-sheet");
    await page.closeSheet();
  } else skipped.push(`${page.name}-more-sheet`);

  page.step = "chat-dock";
  await page.tab("Chat");
  await page.waitFor(`document.querySelector(".chat-row")`, "chat rows");
  await page.click(".chat-row", { text: "Why did checkout" });
  await page.waitFor(`document.querySelector(".chat-msg.agent .md-table")`, "the long answer");
  await shot("chat-dock");
}

async function openChatRow(page, text) {
  if (!page.vp.wide && (await page.eval(`document.querySelector(".chat.open") !== null`))) {
    await page.click(".chat-back");
    await page.waitFor(`document.querySelector(".chat-row")`, "chat rows");
  }
  await page.click(".chat-row", { text });
}

const ATTACH_FILES = `(async () => {
  const picker = document.querySelector(".chat-conv input[type=file]");
  const dt = new DataTransfer();
  dt.items.add(new File([new Uint8Array(2400000)], "release-notes-v2.14-final.pdf", { type: "application/pdf" }));
  dt.items.add(new File([new Uint8Array(900000)], "slow-screenshot-staging-dashboard.png", { type: "image/png" }));
  dt.items.add(new File([new Uint8Array(4000)], "fail-trace.log", { type: "text/plain" }));
  picker.files = dt.files;
  picker.dispatchEvent(new Event("change"));
})()`;

async function chatShots(page, base, dir, made, only) {
  const shot = async (label) => {
    if (!only || only.includes(label)) made.push(await page.shot(dir, label));
  };
  // The failed chip is meant to fail (a 502 from the fake uploader), and the
  // empty-list step deletes the chat a wide screen still has open (a 404).
  page.allow.push(/(502|Bad Gateway)[^]*\/api\/chat\/upload\?name=fail-/, /(404|Not Found)[^]*\/api\/chat\/messages/);
  const scrollTo = async (selector, block = "center") => {
    await page.eval(`document.querySelector(${JSON.stringify(selector)}).scrollIntoView({ block: ${JSON.stringify(block)} })`);
    await sleep(SETTLE_MS);
  };

  page.step = "chat-list";
  await page.tab("Chat");
  await page.waitFor(`document.querySelectorAll(".chat-row").length >= 7`, "seeded chats");
  await shot("chat-list");

  page.step = "chat-answer";
  await openChatRow(page, "Why did checkout");
  await page.waitFor(`document.querySelector(".chat-msg.agent .md-table")`, "the long answer");
  await sleep(SETTLE_MS);
  await shot("chat-answer");
  page.step = "chat-answer-table";
  await scrollTo(".md-table-wrap");
  await shot("chat-answer-table");

  page.step = "chat-attachments";
  await openChatRow(page, "Here is the failing build");
  await page.waitFor(`document.querySelector(".chat-attached .chat-chip")`, "the attachments");
  await shot("chat-attachments");

  page.step = "chat-running";
  await openChatRow(page, "Roll staging");
  await page.waitFor(`document.querySelector(".chat-msg.live .chat-typing:not([hidden])") && document.querySelector(".chat-msg.live .md")?.textContent.includes("in progress")`, "the running turn");
  await shot("chat-running");

  page.step = "chat-error";
  await openChatRow(page, "Summarise yesterday");
  await page.waitFor(`document.querySelector(".chat-error")`, "the error turn");
  await shot("chat-error");

  page.step = "chat-empty";
  if (!page.vp.wide && (await page.eval(`document.querySelector(".chat.open") !== null`))) await page.click(".chat-back");
  await page.click(".chat-new");
  await page.waitFor(`document.querySelector(".chat.open .chat-title")?.textContent === "New chat"`, "an empty chat");
  await shot("chat-empty");

  page.step = "chat-composer-chips";
  await page.eval(ATTACH_FILES);
  await page.waitFor(`document.querySelector(".chat-chip.is-ready") && document.querySelector(".chat-chip.is-uploading") && document.querySelector(".chat-chip.is-failed")`, "a chip in each state");
  await page.eval(`(() => { const input = document.querySelector(".chat-input"); input.value = "Can you read these before the standup?"; input.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await shot("chat-composer-chips");

  page.step = "chat-list-empty";
  if (!page.vp.wide) await page.click(".chat-back");
  await page.eval(`fetch("/__preview/nochats").then((res) => res.status)`);
  await page.tab("Sessions");
  await page.tab("Chat");
  await page.waitFor(`!document.querySelector(".chat-empty").hidden`, "the empty chat list");
  await shot("chat-list-empty");
}

async function terminalInputShots(page, base, dir, made, skipped) {
  const shot = async (label) => made.push(await page.shot(dir, label));
  await unlock(page, base, false);
  page.step = "terminal-input";
  await page.eval(`fetch("/__preview/input").then((res) => res.status)`);
  await page.send("Page.navigate", { url: `${base}/` });
  await page.waitFor(`!document.getElementById("app").hidden`, "the app after the input grant");
  await page.tab("Sessions");
  await page.waitFor(`document.querySelector(".srow-wrap")`, "session rows");
  await page.click(".srow", { text: "webhooks" });
  await page.waitFor(`document.querySelector(".term-screen .xterm")`, "the terminal");
  await sleep(TERMINAL_MS);
  await page.click(".term-head button", { text: "Input" });
  await page.waitFor(`document.querySelector(".term-banner.typing")`, "Input mode");
  await sleep(TERMINAL_MS);
  await shot("terminal-input");

  page.step = "terminal-paste-sheet";
  if (page.vp.wide) {
    skipped.push(`${page.name}-terminal-paste-sheet`);
    return;
  }
  await page.eval(`navigator.clipboard.readText = () => Promise.reject(new DOMException("denied", "NotAllowedError"))`);
  await page.click(".keybar .btn", { text: "Paste" });
  await page.waitFor(`document.querySelector("dialog[open] .paste-area")`, "the paste fallback sheet");
  await shot("terminal-paste-sheet");
  await page.closeSheet();
}

// Narrow phones (360px) and the nav the way it looks with chat switched off.
async function narrowShots(page, base, dir, made, skipped) {
  const shot = async (label) => made.push(await page.shot(dir, label));
  await unlock(page, base);
  page.step = "approvals";
  await shot("approvals");
  page.step = "sessions";
  await page.tab("Sessions");
  await page.waitFor(`document.querySelector(".srow-wrap")`, "session rows");
  await shot("sessions");
  page.step = "activity";
  await page.tab("Activity");
  await page.waitFor(`document.querySelector(".entry")`, "activity entries");
  await shot("activity");
  await page.click(".filters .chipbtn", { text: "Alerts" });
  await page.waitFor(`document.querySelector("#panel .alerts")`, "alerts");
  await page.eval(`document.querySelector('#panel .alert[data-alert="al-3"]').scrollIntoView({ block: "center" })`);
  await shot("activity-alerts");
  await alertActionShots(page, shot);
  page.step = "more-sheet";
  if (await page.eval(`Boolean(document.querySelector("#nav .nav-item.more"))`)) {
    await page.click("#nav .nav-item.more");
    await page.waitFor(`document.querySelector("dialog[open]")`, "the More sheet");
    await shot("more-sheet");
    await page.closeSheet();
  } else skipped.push(`${page.name}-more-sheet`);
  page.step = "grants";
  await page.tab("Grants");
  await page.waitFor(`document.querySelector(".grant-row")`, "grant rows");
  await shot("grants");
  page.step = "settings";
  await page.tab("Settings");
  await page.waitFor(`document.querySelector(".seg")`, "the mode control");
  await shot("settings");
  await page.eval(`fetch("/__preview/empty").then((res) => res.status)`);
  await chatShots(page, base, dir, made, PLAN_SHOTS.narrow);
}

async function noChatShots(page, base, dir, made) {
  const shot = async (label) => made.push(await page.shot(dir, label));
  await unlock(page, base);
  page.step = "approvals";
  await shot("approvals");
  page.step = "settings";
  await page.tab("Settings");
  await page.waitFor(`document.querySelector(".seg")`, "the mode control");
  await shot("settings");
}

function startServer(port, env = {}) {
  const child = spawn(join(here, "serve.sh"), [String(port)], { stdio: ["ignore", "pipe", "pipe"], detached: true, env: { ...process.env, ...env } });
  let output = "";
  const ready = new Promise((resolveReady, reject) => {
    const timer = setTimeout(() => reject(new Error(`the preview server printed no URL in time:\n${output}`)), SERVER_TIMEOUT_MS);
    const read = (chunk) => {
      output += chunk.toString("utf8");
      const m = output.match(/preview: (http:\/\/127\.0\.0\.1:\d+)\//);
      if (m) {
        clearTimeout(timer);
        resolveReady(m[1]);
      }
    };
    child.stdout.on("data", read);
    child.stderr.on("data", read);
    child.on("exit", (code) => {
      clearTimeout(timer);
      reject(new Error(`the preview server exited early (${code}):\n${output}`));
    });
  });
  ready.catch(() => {});
  return { child, ready };
}

function killGroup(child, signal) {
  try {
    process.kill(-child.pid, signal);
  } catch {
    return;
  }
}

async function stop(child) {
  if (child.exitCode !== null || child.signalCode !== null) return;
  const exited = new Promise((done) => child.once("exit", done));
  killGroup(child, "SIGTERM");
  const timer = setTimeout(() => killGroup(child, "SIGKILL"), STOP_TIMEOUT_MS);
  await exited;
  clearTimeout(timer);
}

async function main() {
  const outArg = process.argv[2];
  if (!outArg) {
    console.error("usage: node web/preview/shots.mjs <output-dir> [port]");
    return 2;
  }
  if (!existsSync(chromeBin)) {
    console.error(`chrome not found at ${chromeBin}; set CHROME_BIN`);
    return 2;
  }
  const outDir = resolve(outArg);
  const port = process.argv[3] || 0;
  mkdirSync(outDir, { recursive: true });
  mkdirSync(profile, { recursive: true });
  mkdirSync(join(cache, "tmp"), { recursive: true });
  const problems = [];
  const made = [];
  const skipped = [];
  const servers = [];
  let chrome = null;
  try {
    chrome = spawn(
      chromeBin,
      ["--headless=new", "--remote-debugging-pipe", `--user-data-dir=${profile}`, "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--hide-scrollbars", "about:blank"],
      { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"], detached: true, env: { ...process.env, TMPDIR: join(cache, "tmp") } },
    );
    chrome.stderr.resume();
    const cdp = new Cdp(chrome);
    for (const [name, vp] of selected()) {
      const server = startServer(port, vp.env);
      servers.push(server);
      const base = await server.ready;
      console.log(`${name}: ${base}`);
      const groups = {
        lock: (page) => lockShots(page, base, outDir, made),
        dock: (page) => dockShots(page, base, outDir, made, skipped),
        app: (page) => appShots(page, base, outDir, made),
        chat: async (page) => {
          await unlock(page, base, false);
          await chatShots(page, base, outDir, made);
        },
        terminal: (page) => terminalInputShots(page, base, outDir, made, skipped),
        narrow: (page) => narrowShots(page, base, outDir, made, skipped),
        nochat: (page) => noChatShots(page, base, outDir, made),
      };
      for (const group of planOf(vp)) await withPage(cdp, name, vp, problems, groups[group]);
      await stop(server.child);
    }
  } catch (err) {
    problems.push(String(err.stack || err));
  } finally {
    if (chrome) await stop(chrome);
    for (const server of servers) await stop(server.child);
  }
  for (const [name, vp] of selected()) {
    for (const label of planOf(vp).flatMap((group) => PLAN_SHOTS[group])) {
      const file = `${name}-${label}.png`;
      if (!made.includes(file) && !skipped.includes(`${name}-${label}`)) problems.push(`missing screenshot ${file}`);
    }
  }
  for (const item of skipped) console.log(`skipped ${item} (the screen has no such feature)`);
  console.log(`${made.length} screenshots in ${outDir}`);
  for (const p of problems) console.error(`PROBLEM ${p}`);
  return problems.length === 0 ? 0 : 1;
}

process.exitCode = await main();
