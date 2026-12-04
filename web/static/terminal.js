import { FitAddon } from "./vendor/addon-fit.mjs";
import { WebglAddon } from "./vendor/addon-webgl.mjs";
import { Terminal } from "./vendor/xterm.mjs";
import { h, icon } from "./dom.js";
import { capName, keepAlive, warmsInput } from "./lib.js";
import { openHistory } from "./termhistory.js";
import { MOMENTUM_MIN, createMomentum, createTouchScroll, historyShortcut } from "./historylib.js";
import { pasteSheet, readClipboard } from "./paste.js";
import { KEYBAR_KEYS, NOTICE_LONG_MS, NOTICE_MS, PASTE_KEYS, PASTE_NOT_TYPING, USER_EVENTS, banner, HEADER_ACTIONS, canTypeNow, closeText, createInputGate, ctrlChar, encodeInput, hardenTerminal, installStyleNonce, keybarBytes, paneLabel, preparePaste, resizeFrame, saveFont, stepFont, storedFont, styleNonce, terminalOptions, wsUrl } from "./termlib.js";
import { uploadFile } from "./upload.js";
import { displayName, formatSize, pasteIntent, precheck, terminalPaste, transferFiles, uploadErrorText } from "./uploadlib.js";
import { WHEEL_HINT, WHEEL_MIN_INTERVAL_MS, createDragGate, createScrollTracker, createWheelAccumulator, createWheelBatcher, isTyping, latestSteps, parseWheelNotice, stepCell, wheelFrame } from "./wheellib.js";

installStyleNonce(document, styleNonce(document));

const FIT_DELAY_MS = 100;
const HINT_MS = 4000;

function newTerminal(options) {
  const term = new Terminal(options);
  hardenTerminal(term);
  const fit = new FitAddon();
  term.loadAddon(fit);
  return { term, fit };
}

function useWebgl(term) {
  try {
    const webgl = new WebglAddon();
    webgl.onContextLoss(() => webgl.dispose());
    term.loadAddon(webgl);
  } catch {
    return;
  }
}

export function openTerminalView(deps, target, first) {
  const { machine, pane } = target;
  const label = paneLabel(machine, pane);
  const storage = (() => {
    try {
      return window.localStorage;
    } catch {
      return null;
    }
  })();
  let mode = first.mode;
  let generation = 0;
  let socket = null;
  let ended = false;
  let busy = false;
  let destroyed = false;
  let ctrlArmed = false;
  let fitTimer = null;
  let history = null;
  let momentum = null;
  let motionFrame = 0;
  let flushFrame = 0;
  let multiTouch = false;
  let wheelAllowed = first.wheel === true;
  let wheelHinted = false;
  let hintTimer = null;
  let lastFlushAt = -Infinity;

  const touchScroll = createTouchScroll();
  const dragGate = createDragGate();
  const wheelAccum = createWheelAccumulator();
  const batcher = createWheelBatcher();
  const tracker = createScrollTracker();
  const gate = createInputGate();
  let fontSize = storedFont(storage);
  const { term, fit } = newTerminal({ ...terminalOptions(mode), fontSize });

  const bannerEl = h("div", { class: "term-banner" });
  const announceEl = h("p", { class: "sr-only", role: "status", "aria-live": "polite" });
  let announced = "";
  const closedTitle = h("h2", { class: "term-closed-title", text: "Session closed" });
  const closedText = h("p", { class: "dim" });
  const flashEl = h("p", { id: "term-flash", class: "toast", role: "status" });
  const approvalsEl = h("div", { class: "term-approvals" });
  const host = h("div", { class: "term-host" });
  const closeButton = h("button", { class: "btn icon", type: "button", "aria-label": "Close terminal", onclick: () => destroy() }, icon("x", 20));
  const nameEl = h(
    "span",
    { class: "term-name" },
    h("span", { class: "term-dot", "aria-hidden": "true", text: "●" }),
    h("span", { class: "term-machine", text: `${machine === "" ? "local" : machine} /` }),
    h("span", { class: "term-title", text: capName(target.title || pane) }),
  );
  const headerButton = (action, onclick) => h("button", { class: "btn slim iconic", type: "button", "aria-label": action.label, title: action.text, onclick }, icon(action.icon, 18), h("span", { class: "btn-txt", text: action.text }));
  const latestButton = headerButton(HEADER_ACTIONS.latest, () => jumpLatest());
  latestButton.classList.add("latest");
  latestButton.hidden = true;
  const historyButton = headerButton(HEADER_ACTIONS.history, () => showHistory());
  const smaller = headerButton(HEADER_ACTIONS.smaller, () => setFont(-1));
  const larger = headerButton(HEADER_ACTIONS.larger, () => setFont(1));
  smaller.classList.add("font");
  larger.classList.add("font");
  const inputButton = h("button", { class: "btn slim toggle danger", type: "button", "aria-pressed": "false", text: "Input", onclick: () => toggleInput() });
  const reopenButton = h("button", { class: "btn primary", type: "button", text: "Open again", onclick: () => reopen() });
  const closedOverlay = h("div", { class: "term-closed", role: "alert", hidden: true }, closedTitle, closedText, reopenButton);
  const ctrlButton = h("button", { class: "btn key", type: "button", "aria-pressed": "false", text: "Ctrl", onclick: () => armCtrl() });
  const keyButtons = KEYBAR_KEYS.map((key) => (key.name === "Ctrl" ? ctrlButton : h("button", { class: "btn key", type: "button", text: key.label, "aria-label": key.name, onclick: () => sendBytes(keybarBytes(key.name)) })));
  const picker = h("input", { type: "file", multiple: true, hidden: true, tabindex: "-1", "aria-hidden": "true" });
  const pasteButton = h("button", { class: "btn key", type: "button", text: PASTE_KEYS.paste.label, "aria-label": PASTE_KEYS.paste.aria, onclick: () => pasteFromClipboard() });
  const attachButton = h("button", { class: "btn key", type: "button", text: PASTE_KEYS.attach.label, "aria-label": PASTE_KEYS.attach.aria, onclick: () => picker.click() });
  keyButtons.splice(keyButtons.findIndex((b) => b.textContent === "Tab") + 1, 0, pasteButton, attachButton);
  const keybar = h("div", { class: "keybar", role: "group", "aria-label": "Terminal keys", hidden: true }, keyButtons, picker);
  // On a wide window with a mouse the key bar stays hidden, so the same Attach
  // action lives in the header, shown only while typing.
  const headAttach = h("button", { class: "btn slim iconic head-attach", type: "button", "aria-label": PASTE_KEYS.attach.aria, title: PASTE_KEYS.attach.aria, hidden: true, onclick: () => picker.click() }, icon("paperclip", 18), h("span", { class: "btn-txt", text: PASTE_KEYS.attach.label }));
  const headEl = h("div", { class: "term-head" }, closeButton, nameEl, h("span", { class: "grow" }), latestButton, historyButton, smaller, larger, headAttach, inputButton);
  const screen = h(
    "section",
    { class: "term-screen", "aria-label": `Terminal ${label}` },
    headEl,
    bannerEl,
    announceEl,
    flashEl,
    h("div", { class: "term-stage" }, host, closedOverlay),
    approvalsEl,
    keybar,
  );
  const appRoot = document.getElementById("app");
  const inputWarm = keepAlive((force) => deps.prefetchInput(force), { doc: document });

  function syncWarm() {
    if (warmsInput({ mode, ended, destroyed, granted: deps.inputGranted() })) inputWarm.start();
    else inputWarm.stop();
  }

  function isOpen() {
    return socket !== null && socket.readyState === WebSocket.OPEN;
  }

  function paintBanner() {
    const b = ended ? { text: `closed · ${label}`, tone: "dim" } : banner(machine, pane, mode);
    bannerEl.className = `term-banner tone-${b.tone}${mode === "input" && !ended ? " typing" : ""}`;
    bannerEl.textContent = b.text;
    const spoken = ended ? "Session closed" : mode === "input" ? "Typing into the session" : "Viewing the session";
    if (spoken !== announced) {
      announced = spoken;
      announceEl.textContent = spoken;
    }
    inputButton.setAttribute("aria-pressed", String(mode === "input" && !ended));
    inputButton.disabled = busy || ended;
    reopenButton.disabled = busy;
    closedOverlay.hidden = !ended;
    const showKeys = mode === "input" && !ended;
    headAttach.hidden = !showKeys;
    if (keybar.hidden === showKeys) {
      keybar.hidden = !showKeys;
      // The dock sits just above the key bar, so hiding or showing it moves the
      // dock's buttons into where the keys were: re-render so it re-settles.
      deps.onOverlay();
    }
    ctrlButton.setAttribute("aria-pressed", String(ctrlArmed));
  }

  function setFont(dir) {
    fontSize = stepFont(fontSize, dir);
    term.options.fontSize = fontSize;
    saveFont(storage, fontSize);
    fit.fit();
  }

  function showHistory() {
    if (history !== null || destroyed) return;
    screen.inert = true;
    history = openHistory({
      machine,
      pane,
      name: capName(target.title || pane),
      fontSize,
      newTerminal,
      useWebgl,
      fail: deps.fail,
      onClose: () => {
        history = null;
        screen.inert = false;
        deps.onOverlay();
      },
    });
    deps.onOverlay();
  }

  function onHistoryKey(e) {
    const action = historyShortcut(e, { mode, open: history !== null });
    if (action === null) return false;
    e.preventDefault();
    if (action === "open") showHistory();
    else history.close();
    return true;
  }

  function armCtrl() {
    ctrlArmed = !ctrlArmed;
    paintBanner();
    term.focus();
  }

  function sendSize() {
    const frame = resizeFrame(term.cols, term.rows);
    if (frame !== null && isOpen()) socket.send(frame);
  }

  function cellHeight() {
    const screenEl = host.querySelector(".xterm-screen");
    return screenEl && term.rows > 0 ? screenEl.clientHeight / term.rows : 0;
  }

  function paintLatest() {
    latestButton.hidden = ended || !wheelAllowed || tracker.above() === 0;
    headEl.classList.toggle("has-latest", !latestButton.hidden);
  }

  function stopScroll() {
    cancelAnimationFrame(motionFrame);
    cancelAnimationFrame(flushFrame);
    flushFrame = 0;
    momentum = null;
    batcher.clear();
    wheelAccum.reset();
  }

  function forgetScroll() {
    stopScroll();
    tracker.reset();
    paintLatest();
  }

  function notify(text, tone, ms) {
    flashEl.className = `toast tone-${tone}`;
    flashEl.textContent = text;
    clearTimeout(hintTimer);
    if (ms > 0) {
      hintTimer = setTimeout(() => {
        flashEl.textContent = "";
      }, ms);
    }
  }

  function hintInput() {
    if (wheelHinted) return;
    wheelHinted = true;
    notify(WHEEL_HINT, "phos", HINT_MS);
  }

  function sendWheel(dir, n) {
    const frame = wheelFrame(dir, n);
    if (frame === null || !isOpen()) return false;
    socket.send(frame);
    tracker.sent(dir, n);
    paintLatest();
    return true;
  }

  function flushWheel(now) {
    flushFrame = 0;
    if (now - lastFlushAt >= WHEEL_MIN_INTERVAL_MS) {
      lastFlushAt = now;
      const next = batcher.take();
      if (next !== null && !sendWheel(next.dir, next.n)) batcher.clear();
    }
    if (batcher.pending() !== 0) flushFrame = requestAnimationFrame(flushWheel);
  }

  function queueWheel(steps) {
    if (steps === 0) return;
    if (!wheelAllowed) {
      hintInput();
      return;
    }
    batcher.add(steps);
    if (flushFrame === 0) flushFrame = requestAnimationFrame(flushWheel);
  }

  function glide(at) {
    motionFrame = requestAnimationFrame((now) => {
      if (momentum === null || destroyed) return;
      queueWheel(momentum.step(now - at));
      if (momentum.done()) momentum = null;
      else glide(now);
    });
  }

  function jumpLatest() {
    const steps = latestSteps(tracker.above());
    stopScroll();
    queueWheel(steps);
  }

  function setWheel(ok) {
    if (ok === wheelAllowed) return;
    wheelAllowed = ok;
    if (!ok) {
      wheelHinted = false;
      stopScroll();
    }
    paintLatest();
  }

  function sendBytes(text) {
    if (mode !== "input" || !isOpen() || text === "") return;
    if (isTyping(text)) forgetScroll();
    for (const chunk of encodeInput(text)) socket.send(chunk);
  }

  function canType() {
    return canTypeNow({ mode, ended, open: isOpen() });
  }

  // typeIn hands text to xterm's paste, which brackets it when the program
  // asked for that and emits it through onData, so it takes the same road as
  // typing: the Input-mode check, the input gate and the socket. A tap, the
  // paste sheet's Send, a finished upload or a paste event is the person's own
  // action, so it opens the gate just as a key on the terminal would; remote
  // output never reaches this function.
  function typeIn(text) {
    if (text === "" || !canType()) return false;
    if (ctrlArmed) {
      ctrlArmed = false;
      paintBanner();
    }
    gate.userEvent();
    term.paste(text);
    return true;
  }

  function deliverText(text) {
    const prepared = preparePaste(text);
    if (!prepared.ok) {
      notify(prepared.reason, "flake", NOTICE_LONG_MS);
      return;
    }
    if (!typeIn(prepared.text)) notify(PASTE_NOT_TYPING, "flake", NOTICE_MS);
  }

  async function pasteFromClipboard() {
    if (!canType()) {
      notify(PASTE_NOT_TYPING, "flake", NOTICE_MS);
      return;
    }
    const clip = await readClipboard();
    if (destroyed) return;
    if (clip.ok) {
      deliverText(clip.text);
      return;
    }
    const typed = await pasteSheet();
    if (destroyed || typed === null) return;
    deliverText(typed);
  }

  async function attachFiles(files) {
    if (!canType()) {
      notify(PASTE_NOT_TYPING, "flake", NOTICE_MS);
      return;
    }
    const checked = precheck(files, 0);
    if (checked.message !== "") notify(checked.message, "fail", NOTICE_LONG_MS);
    const paths = [];
    let failure = "";
    for (const [i, file] of checked.accepted.entries()) {
      notify(`Uploading ${displayName(file.name)} (${formatSize(file.size)}) ${i + 1}/${checked.accepted.length}…`, "running", 0);
      try {
        paths.push((await uploadFile(file)).path);
      } catch (err) {
        if (destroyed) return;
        if (err && err.status === 401) {
          deps.fail(err);
          return;
        }
        failure = `${displayName(file.name)}: ${uploadErrorText(err)}`;
      }
      if (destroyed) return;
    }
    const text = terminalPaste(paths);
    if (text === "") {
      if (failure !== "") notify(failure, "fail", NOTICE_LONG_MS);
      return;
    }
    if (!typeIn(text)) {
      notify(`Uploaded, but the session is no longer taking input. ${paths.join(" ")}`, "flake", NOTICE_LONG_MS);
      return;
    }
    const pasted = paths.length === 1 ? "Pasted the file's path." : `Pasted ${paths.length} paths.`;
    if (failure !== "") notify(`${pasted} ${failure}`, "flake", NOTICE_LONG_MS);
    else notify(pasted, "phos", NOTICE_MS);
  }

  function connect(ticket) {
    if (destroyed) return;
    generation += 1;
    const mine = generation;
    if (socket !== null) {
      const old = socket;
      socket = null;
      old.onmessage = null;
      old.onclose = null;
      old.close(1000);
    }
    mode = ticket.mode;
    ended = false;
    ctrlArmed = false;
    wheelAllowed = ticket.wheel === true;
    stopScroll();
    paintLatest();
    term.options.disableStdin = mode !== "input";
    term.reset();
    closedText.textContent = "";
    paintBanner();
    syncWarm();
    const sock = new WebSocket(wsUrl(location, ticket.ticket));
    sock.binaryType = "arraybuffer";
    socket = sock;
    sock.onopen = () => {
      if (mine !== generation) return;
      fit.fit();
      sendSize();
      if (mode === "input") term.focus();
    };
    sock.onmessage = (event) => {
      if (mine !== generation) return;
      if (typeof event.data === "string") {
        const ok = parseWheelNotice(event.data);
        if (ok !== null) setWheel(ok);
        return;
      }
      term.write(new Uint8Array(event.data));
    };
    sock.onclose = (event) => {
      if (mine !== generation) return;
      socket = null;
      ended = true;
      closedText.textContent = closeText(event.reason, deps.mux());
      ctrlArmed = false;
      stopScroll();
      paintLatest();
      paintBanner();
      syncWarm();
    };
  }

  async function toggleInput() {
    if (busy || ended) return;
    busy = true;
    paintBanner();
    try {
      connect(mode === "input" ? await deps.view() : await deps.input());
    } catch (err) {
      deps.fail(err);
    } finally {
      busy = false;
      paintBanner();
    }
  }

  async function reopen() {
    if (busy) return;
    busy = true;
    paintBanner();
    try {
      connect(await deps.reopen());
    } catch (err) {
      deps.fail(err);
    } finally {
      busy = false;
      paintBanner();
    }
  }

  function destroy() {
    if (destroyed) return;
    destroyed = true;
    document.removeEventListener("keydown", onHistoryKey);
    if (history !== null) history.close();
    syncWarm();
    generation += 1;
    clearTimeout(fitTimer);
    clearTimeout(hintTimer);
    stopScroll();
    resizeWatch.disconnect();
    if (socket !== null) {
      socket.onmessage = null;
      socket.onclose = null;
      socket.close(1000);
      socket = null;
    }
    term.dispose();
    screen.remove();
    appRoot.inert = false;
    deps.onDestroy();
  }

  term.onData((data) => {
    if (mode !== "input" || !gate.allowed()) return;
    const text = ctrlArmed ? ctrlChar(data) : data;
    if (ctrlArmed) {
      ctrlArmed = false;
      paintBanner();
    }
    sendBytes(text);
  });
  term.onBinary((data) => {
    if (mode !== "input" || !isOpen() || !gate.allowed()) return;
    socket.send(Uint8Array.from(data, (c) => c.charCodeAt(0)));
  });
  term.onResize(() => sendSize());

  const resizeWatch = new ResizeObserver(() => {
    clearTimeout(fitTimer);
    fitTimer = setTimeout(() => {
      const buf = term.buffer.active;
      const atBottom = buf.viewportY >= buf.baseY;
      fit.fit();
      if (atBottom) term.scrollToBottom();
    }, FIT_DELAY_MS);
  });

  for (const name of USER_EVENTS) host.addEventListener(name, () => gate.userEvent(), true);
  host.addEventListener(
    "paste",
    (e) => {
      const intent = pasteIntent(e.clipboardData);
      if (intent.kind !== "files") return;
      e.preventDefault();
      e.stopPropagation();
      attachFiles(intent.files);
    },
    true,
  );
  picker.addEventListener("change", () => {
    const files = transferFiles(picker);
    picker.value = "";
    attachFiles(files);
  });
  host.addEventListener(
    "wheel",
    (e) => {
      e.stopPropagation();
      if (e.ctrlKey) return;
      e.preventDefault();
      queueWheel(wheelAccum.add(e.deltaY, e.deltaMode, { cell: cellHeight(), rows: term.rows }));
    },
    { capture: true, passive: false },
  );
  host.addEventListener(
    "touchstart",
    (e) => {
      stopScroll();
      multiTouch = e.touches.length > 1;
      if (multiTouch) {
        touchScroll.end(0);
        return;
      }
      const touch = e.touches[0];
      touchScroll.start(touch.clientY, e.timeStamp);
      dragGate.start(touch.clientX, touch.clientY);
    },
    { passive: true },
  );
  host.addEventListener(
    "touchmove",
    (e) => {
      if (multiTouch || e.touches.length !== 1) return;
      const touch = e.touches[0];
      const steps = touchScroll.move(touch.clientY, e.timeStamp, stepCell(cellHeight()));
      if (!dragGate.move(touch.clientX, touch.clientY)) return;
      if (e.cancelable) e.preventDefault();
      queueWheel(steps);
    },
    { passive: false },
  );
  host.addEventListener(
    "touchend",
    (e) => {
      if (e.touches.length > 0) return;
      const ignored = multiTouch;
      multiTouch = false;
      const velocity = touchScroll.end(e.timeStamp);
      if (ignored || !dragGate.dragging()) return;
      if (e.cancelable) e.preventDefault();
      if (Math.abs(velocity) < MOMENTUM_MIN) return;
      momentum = createMomentum(velocity);
      glide(e.timeStamp);
    },
    { passive: false },
  );
  host.addEventListener("touchcancel", () => {
    multiTouch = false;
    touchScroll.end(0);
  });
  appRoot.inert = true;
  document.body.append(screen);
  document.addEventListener("keydown", onHistoryKey);
  term.attachCustomKeyEventHandler((e) => {
    if (e.type === "keydown" && onHistoryKey(e)) return false;
    if (e.type !== "keydown" || !e.ctrlKey || e.metaKey || e.altKey || e.key !== "]") return true;
    destroy();
    return false;
  });
  term.open(host);
  useWebgl(term);
  fit.fit();
  resizeWatch.observe(host);
  connect(first);
  return {
    destroy,
    mode: () => mode,
    historyOpen: () => history !== null,
    keybarShown: () => !keybar.hidden,
    approvalsRoot: approvalsEl,
    machine,
    pane,
  };
}
