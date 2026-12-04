import { apiText } from "./api.js";
import { h, icon } from "./dom.js";
import { MOMENTUM_MIN, createHistoryModel, createMomentum, createTouchScroll, historyOptions, historyStatus, historyTitle, historyUrl } from "./historylib.js";

export function openHistory({ machine, pane, name, fontSize, newTerminal, useWebgl, fail, onClose }) {
  const { term, fit } = newTerminal(historyOptions(fontSize));
  let closed = false;
  const titleEl = h("span", { class: "term-name", text: historyTitle(name, { phase: "loading" }) });
  const statusEl = h("p", { class: "hist-status", role: "status", hidden: true });
  const closeButton = h("button", { class: "btn icon", type: "button", "aria-label": "Close history", onclick: () => close() }, icon("x", 20));
  const refreshButton = h("button", { class: "btn icon", type: "button", "aria-label": "Reload history", onclick: () => model.load() }, icon("refresh", 20));
  const host = h("div", { class: "hist-host" });
  const screen = h(
    "section",
    { class: "term-history", role: "dialog", "aria-modal": "true", "aria-label": `History of ${name}`, tabindex: "-1" },
    h("div", { class: "term-head" }, closeButton, titleEl, refreshButton),
    h("div", { class: "hist-stage" }, host, statusEl),
  );

  function paint(state) {
    if (closed) return;
    titleEl.textContent = historyTitle(name, state);
    const status = historyStatus(state);
    statusEl.textContent = status;
    statusEl.hidden = status === "";
    refreshButton.disabled = state.phase === "loading";
    if (state.phase === "error") term.reset();
    if (state.phase !== "ready") return;
    term.reset();
    term.write(state.text, () => {
      if (!closed) term.scrollToBottom();
    });
  }

  const model = createHistoryModel(
    () =>
      apiText(historyUrl(machine, pane)).catch((err) => {
        if (err && err.status === 401) fail(err);
        throw err;
      }),
    paint,
  );
  const resizeWatch = new ResizeObserver(() => {
    if (!closed) fit.fit();
  });

  const scroller = createTouchScroll();
  let momentum = null;
  let frame = 0;
  const cellHeight = () => {
    const screenEl = host.querySelector(".xterm-screen");
    return screenEl && term.rows > 0 ? screenEl.clientHeight / term.rows : 0;
  };

  function stopMomentum() {
    cancelAnimationFrame(frame);
    momentum = null;
  }

  function glide(at) {
    frame = requestAnimationFrame((now) => {
      if (momentum === null || closed) return;
      const lines = momentum.step(now - at);
      if (lines !== 0) term.scrollLines(lines);
      if (momentum.done()) momentum = null;
      else glide(now);
    });
  }

  host.addEventListener(
    "touchstart",
    (e) => {
      stopMomentum();
      if (e.touches.length === 1) scroller.start(e.touches[0].clientY, e.timeStamp);
    },
    { passive: true },
  );
  host.addEventListener(
    "touchmove",
    (e) => {
      e.preventDefault();
      if (e.touches.length !== 1) return;
      const lines = scroller.move(e.touches[0].clientY, e.timeStamp, cellHeight());
      if (lines !== 0) term.scrollLines(lines);
    },
    { passive: false },
  );
  host.addEventListener("touchend", (e) => {
    const velocity = scroller.end(e.timeStamp);
    if (Math.abs(velocity) < MOMENTUM_MIN) return;
    momentum = createMomentum(velocity);
    glide(e.timeStamp);
  });
  host.addEventListener("touchcancel", () => {
    scroller.end(0);
  });

  function close() {
    if (closed) return;
    closed = true;
    stopMomentum();
    model.close();
    resizeWatch.disconnect();
    term.dispose();
    screen.remove();
    onClose();
  }

  document.body.append(screen);
  term.open(host);
  useWebgl(term);
  fit.fit();
  resizeWatch.observe(host);
  screen.focus({ preventScroll: true });
  model.load();
  return { close, isOpen: () => !closed, reload: () => model.load() };
}
