import { h, replaceChildren } from "./dom.js";
import { enterAction, isTypingTarget } from "./lib.js";

const dialog = document.getElementById("sheet");
const titleEl = document.getElementById("sheet-title");
const bodyEl = document.getElementById("sheet-body");
const actionsEl = document.getElementById("sheet-actions");

const watchers = [];
let resolver = null;
let enterValue;
let keyValues = {};
let openedAt = 0;
let focusMoved = false;

function finish(value) {
  if (resolver === null) return;
  const resolve = resolver;
  resolver = null;
  if (dialog.open) dialog.close();
  for (const watcher of watchers) watcher();
  resolve(value);
}

dialog.addEventListener("cancel", (e) => {
  e.preventDefault();
  finish(null);
});
dialog.addEventListener("close", () => {
  if (!dialog.open) finish(null);
});
dialog.addEventListener("click", (e) => {
  if (e.target === dialog) finish(null);
});
dialog.addEventListener("focusin", () => {
  focusMoved = true;
});
dialog.addEventListener("keydown", (e) => {
  if (Object.hasOwn(keyValues, e.key) && keyValues[e.key] !== undefined && !e.metaKey && !e.ctrlKey && !e.altKey && !e.repeat && !isTypingTarget(e.target)) {
    e.preventDefault();
    finish(keyValues[e.key]);
    return;
  }
  if (e.key !== "Enter") return;
  if (enterAction({ armed: enterValue !== undefined, focusMoved, elapsedMs: Date.now() - openedAt, repeat: e.repeat }) !== "confirm") return;
  e.preventDefault();
  finish(enterValue);
});

export const sheet = {
  get isOpen() {
    return dialog.open;
  },
  close() {
    finish(null);
  },
  watch(watcher) {
    watchers.push(watcher);
  },
  show({ title = "", body = [], buttons = [], cancelLabel = "Cancel", enterConfirms, tall = false, keys = {}, guardMs = 0 }) {
    finish(null);
    dialog.classList.toggle("tall", tall);
    titleEl.textContent = title;
    titleEl.hidden = title === "";
    replaceChildren(bodyEl, body);
    const cancel = h("button", { class: "btn sheet-btn", type: "button", text: cancelLabel, onclick: () => finish(null) });
    const choices = buttons.map((b) => h("button", { class: `btn sheet-btn tone-btn-${b.tone || "item"}`, type: "button", onclick: () => (Date.now() - openedAt < guardMs ? null : (b.onPick?.(), finish(b.value))) }, h("span", { text: b.label }), b.hint ? h("span", { class: "kbd-hint", text: b.hint }) : null));
    replaceChildren(actionsEl, enterConfirms === undefined ? null : h("p", { class: "enter-hint dim", text: "Enter confirms. Tab to Cancel to back out." }), choices, cancel);
    enterValue = enterConfirms;
    keyValues = keys;
    openedAt = Date.now();
    focusMoved = false;
    const answer = new Promise((resolve) => {
      resolver = resolve;
    });
    dialog.showModal();
    cancel.focus();
    focusMoved = false;
    for (const watcher of watchers) watcher();
    return answer;
  },
};
