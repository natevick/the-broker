import { api, ApiError } from "./api.js";
import { atBottom, chatRows, collapseText, emptyView, enterSends, loadView, longCell, missedAnswer, parseMarkdown, reduceChat, sendFailure, sentView, stepsLabel } from "./chatlib.js";
import { h, icon, replaceChildren } from "./dom.js";
import { sheet } from "./sheet.js";
import { uploadFile } from "./upload.js";
import { attachmentsFor, carriesFiles, chipFor, chipStatus, composeState, displayName, newChipId, pasteIntent, precheck, reduceChips, sentChipLabel, transferFiles, uploadErrorText } from "./uploadlib.js";

const POLL_MS = 5000;
const LIVE_MS = 60;
const LIVE_SLOW_MS = 300;
const LIVE_SLOW_CHARS = 50_000;
const GROW_SHARE = 0.4;
const EVENTS = ["state", "delta", "activity", "message", "error", "done"];

function inline(nodes) {
  return nodes.map((n) => {
    switch (n.t) {
      case "br":
        return h("br");
      case "code":
        return h("code", { class: "md-inline", text: n.text });
      case "b":
        return h("strong", {}, inline(n.children));
      case "i":
        return h("em", {}, inline(n.children));
      default:
        return n.text;
    }
  });
}

function copyButton(text, flash) {
  const button = h("button", { class: "btn slim md-copy", type: "button", text: "Copy" });
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(text);
      button.textContent = "Copied";
      setTimeout(() => {
        button.textContent = "Copy";
      }, 1500);
    } catch {
      flash("Copy is not available here.", "flake");
    }
  });
  return button;
}

function blocks(list, flash) {
  return list.map((b) => {
    switch (b.t) {
      case "h":
        return h("p", { class: `md-h md-h${b.level}`, role: "heading", "aria-level": String(b.level) }, inline(b.inline));
      case "code":
        return h("div", { class: "md-code" }, h("div", { class: "md-code-head" }, h("span", { class: "dim", text: b.lang }), copyButton(b.text, flash)), h("pre", { class: "md-pre" }, h("code", { text: b.text })));
      case "ul":
      case "ol":
        return h(b.t, { class: "md-list", start: b.t === "ol" && b.start !== 1 ? String(b.start) : undefined }, b.items.map((item) => h("li", {}, inline(item.inline), blocks(item.children, flash))));
      case "quote":
        return h("blockquote", { class: "md-quote" }, blocks(b.blocks, flash));
      case "hr":
        return h("hr", { class: "md-rule" });
      case "table":
        return h(
          "div",
          { class: "md-table-wrap" },
          h(
            "table",
            { class: "md-table" },
            h("thead", {}, h("tr", {}, b.head.map((cell, c) => h("th", { class: `md-${b.align[c]}${longCell(cell) ? " md-long" : ""}` }, inline(cell))))),
            h("tbody", {}, b.rows.map((row) => h("tr", {}, row.map((cell, c) => h("td", { class: `md-${b.align[c]}${longCell(cell) ? " md-long" : ""}` }, inline(cell)))))),
          ),
        );
      case "plain":
        return h("pre", { class: "md-plain", text: b.text });
      default:
        return h("p", { class: "md-p" }, inline(b.inline));
    }
  });
}

function stepsList(activities, open) {
  if (activities.length === 0) return null;
  return h(
    "details",
    { class: "chat-steps", open },
    h("summary", { text: stepsLabel(activities) }),
    h("ul", { class: "chat-step-list" }, activities.map((a) => h("li", {}, h("span", { class: "chat-tool", text: a.tool }), a.summary === "" ? null : h("span", { class: "chat-step dim", text: ` ${a.summary}` })))),
  );
}

function sentChips(attachments) {
  if (!Array.isArray(attachments) || attachments.length === 0) return null;
  return h(
    "div",
    { class: "chat-attached", role: "list", "aria-label": "Attached files" },
    attachments.map((a) => {
      const label = sentChipLabel(a);
      return h("span", { class: "chat-chip sent", role: "listitem", title: label.title }, icon("paperclip", 14), h("span", { class: "chat-chip-name", text: label.name }), h("span", { class: "chat-chip-status dim", text: label.size }));
    }),
  );
}

function userMessage(msg) {
  const collapse = collapseText(msg.text);
  const text = msg.text.trim() === "" ? null : h("p", { class: "chat-text", text: collapse.collapsed ? `${collapse.head}…` : msg.text });
  const bubble = h("div", { class: "chat-bubble" }, text, sentChips(msg.attachments));
  if (text !== null && collapse.collapsed) {
    let open = false;
    const toggle = h("button", { class: "btn slim chat-toggle", type: "button", text: "Show all" });
    toggle.addEventListener("click", () => {
      open = !open;
      text.textContent = open ? msg.text : `${collapse.head}…`;
      toggle.textContent = open ? "Show less" : "Show all";
    });
    bubble.append(toggle);
  }
  return h("div", { class: "chat-msg me" }, bubble);
}

function agentMessage(msg, flash) {
  const empty = msg.text === "" && !msg.error;
  return h(
    "div",
    { class: "chat-msg agent" },
    h(
      "div",
      { class: "chat-bubble" },
      stepsList(msg.activities || [], false),
      msg.text === "" ? null : h("div", { class: "md" }, blocks(parseMarkdown(msg.text), flash)),
      empty ? h("p", { class: "dim", text: "(no reply)" }) : null,
      msg.error ? h("p", { class: "chat-error tone-fail", text: msg.error }) : null,
    ),
  );
}

export function createChat({ flash, onLocked }) {
  const touch = window.matchMedia("(pointer: coarse)");
  const drafts = new Map();
  let chats = [];
  let running = [];
  let openId = "";
  let view = emptyView();
  let source = null;
  let active = false;
  let pollTimer = null;
  let liveTimer = null;
  let loadSeq = 0;
  let sending = false;
  let notice = "";
  let live = null;
  let dragDepth = 0;
  const chipsByChat = new Map();
  const filesByChip = new Map();

  const listRows = h("div", { class: "chat-rows" });
  const listEmpty = h("p", { class: "chat-empty dim", text: "No chats yet. Start one." });
  const newButton = h("button", { class: "btn primary chat-new", type: "button", onclick: () => newChat() }, icon("plus", 16), h("span", { text: "New chat" }));
  const list = h("div", { class: "chat-list" }, h("div", { class: "phead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "❯" }), h("h1", { class: "ptitle", text: "Chat" }), h("span", { class: "grow" }), newButton), listRows, listEmpty);

  const backButton = h("button", { class: "btn icon chat-back", type: "button", "aria-label": "Back to chats", onclick: () => closeConversation() }, icon("chevron-left", 20));
  const titleEl = h("span", { class: "chat-title" });
  const workingEl = h("span", { class: "chat-working tone-running", role: "status", hidden: true, text: "working…" });
  const deleteButton = h("button", { class: "btn icon chat-delete", type: "button", "aria-label": "Delete chat", onclick: () => confirmDelete(openId) }, icon("trash", 18));
  const head = h("div", { class: "chat-head" }, backButton, titleEl, workingEl, deleteButton);
  const messagesEl = h("div", { class: "chat-messages" });
  const blankEl = h("p", { class: "chat-blank dim", text: "Ask the agent anything. Attach files with the paperclip." });
  const scrollEl = h("div", { class: "chat-scroll" }, messagesEl, blankEl);
  const noticeEl = h("p", { class: "chat-notice tone-fail", role: "alert", hidden: true });
  const input = h("textarea", { class: "input chat-input", rows: "1", placeholder: "Message the agent", "aria-label": "Message to the agent", autocomplete: "off", enterkeyhint: "enter" });
  const countEl = h("p", { class: "chat-count dim", hidden: true, role: "status" });
  const chipsEl = h("div", { class: "chat-chips", role: "group", "aria-label": "Attachments", hidden: true });
  const picker = h("input", { type: "file", multiple: true, hidden: true, tabindex: "-1", "aria-hidden": "true" });
  const attachButton = h("button", { class: "btn icon chat-attach", type: "button", "aria-label": "Attach files", title: "Attach files", onclick: () => picker.click() }, icon("paperclip", 20));
  const sendButton = h("button", { class: "btn primary chat-send", type: "button", text: "Send", onclick: () => send() });
  const stopButton = h("button", { class: "btn deny chat-send", type: "button", text: "Stop", hidden: true, onclick: () => stop() });
  const composer = h("div", { class: "chat-composer" }, countEl, chipsEl, h("div", { class: "chat-compose-row" }, attachButton, picker, input, sendButton, stopButton));
  const hint = h("p", { class: "chat-hint dim", text: "Pick a chat, or start a new one." });
  const conv = h("div", { class: "chat-conv" }, head, scrollEl, noticeEl, composer);
  const root = h("section", { class: "chat", "aria-label": "agent chat" }, list, conv, hint);

  function syncHeader() {
    const bar = document.getElementById("hdr");
    if (bar) document.documentElement.style.setProperty("--hdr-h", `${bar.offsetHeight}px`);
  }

  function chatInfo() {
    return chats.find((c) => c.id === openId) || (view.chat && view.chat.id === openId ? view.chat : null);
  }

  function paintHead() {
    const info = chatInfo();
    titleEl.textContent = info && info.title !== "" ? info.title : "New chat";
    workingEl.hidden = !view.running;
  }

  function paintList() {
    const rows = chatRows(chats, running, Date.now());
    listEmpty.hidden = rows.length > 0;
    replaceChildren(
      listRows,
      rows.map((r) => {
        const row = h(
          "button",
          { class: "chat-row", type: "button", "aria-current": r.id === openId ? "true" : undefined, onclick: () => openChat(r.id) },
          h("span", { class: "chat-row-title", text: r.title }),
          r.running ? h("span", { class: "chat-dot tone-running", role: "img", "aria-label": "answering", text: "●" }) : null,
          h("span", { class: "chat-row-when dim", text: r.when }),
        );
        row.addEventListener("contextmenu", (e) => {
          e.preventDefault();
          confirmDelete(r.id);
        });
        return row;
      }),
    );
  }

  function chipsOf(id) {
    return chipsByChat.get(id) || [];
  }

  function chipNode(chip) {
    const status = chipStatus(chip);
    return h(
      "span",
      { class: `chat-chip is-${chip.state}`, role: "group", "aria-label": `${chip.name}, ${status}` },
      h("span", { class: "chat-chip-name", text: displayName(chip.name), title: chip.name }),
      h("span", { class: `chat-chip-status ${chip.state === "failed" ? "tone-fail" : "dim"}`, text: status }),
      chip.state === "failed" ? h("button", { class: "chat-chip-btn", type: "button", text: "Retry", "aria-label": `Retry ${chip.name}`, onclick: () => retryChip(openId, chip.id) }) : null,
      h("button", { class: "chat-chip-btn", type: "button", "aria-label": `Remove ${chip.name}`, onclick: () => removeChip(openId, chip.id) }, icon("x", 14)),
    );
  }

  function paintChips() {
    const chips = chipsOf(openId);
    chipsEl.hidden = chips.length === 0;
    replaceChildren(chipsEl, chips.map(chipNode));
  }

  function paintComposer() {
    const chips = chipsOf(openId);
    const state = composeState(input.value, chips);
    const busy = view.running || sending;
    sendButton.hidden = view.running;
    stopButton.hidden = !view.running;
    sendButton.disabled = !state.canSend || busy;
    const message = state.problem || state.waiting || state.skipped || state.count;
    countEl.hidden = message === "";
    countEl.textContent = message;
    countEl.classList.toggle("tone-fail", state.tooLong);
  }

  function paintNotice() {
    const text = notice || view.error;
    noticeEl.hidden = text === "";
    noticeEl.textContent = text;
  }

  function growInput() {
    const max = Math.floor((window.visualViewport ? window.visualViewport.height : window.innerHeight) * GROW_SHARE);
    input.style.height = "auto";
    input.style.height = `${Math.min(input.scrollHeight, max)}px`;
    input.style.overflowY = input.scrollHeight > max ? "auto" : "hidden";
  }

  function keepBottom(change) {
    const stick = atBottom(scrollEl);
    change();
    if (stick) scrollEl.scrollTop = scrollEl.scrollHeight;
  }

  function paintLive() {
    liveTimer = null;
    const { text, activities } = view.partial;
    const show = view.running || text !== "" || activities.length > 0;
    keepBottom(() => {
      if (!show) {
        if (live) live.root.remove();
        live = null;
        return;
      }
      if (!live) {
        const body = h("div", { class: "md" });
        const steps = h("div", { class: "chat-live-steps" });
        const dots = h("p", { class: "chat-typing tone-running", "aria-hidden": "true", text: "working…" });
        live = { body, steps, dots, root: h("div", { class: "chat-msg agent live" }, h("div", { class: "chat-bubble" }, steps, body, dots)) };
        messagesEl.append(live.root);
      }
      replaceChildren(live.steps, stepsList(activities, true));
      replaceChildren(live.body, blocks(parseMarkdown(text), flash));
      live.dots.hidden = !view.running;
    });
  }

  function scheduleLive() {
    if (liveTimer !== null) return;
    liveTimer = setTimeout(paintLive, view.partial.text.length > LIVE_SLOW_CHARS ? LIVE_SLOW_MS : LIVE_MS);
  }

  function paintAll() {
    live = null;
    clearTimeout(liveTimer);
    liveTimer = null;
    replaceChildren(
      messagesEl,
      view.messages.map((m) => (m.role === "user" ? userMessage(m) : agentMessage(m, flash))),
    );
    paintLive();
    paintHead();
    paintChips();
    paintComposer();
    paintNotice();
    scrollEl.scrollTop = scrollEl.scrollHeight;
  }

  function appendMessage(msg) {
    keepBottom(() => {
      if (live) live.root.remove();
      live = null;
      messagesEl.append(msg.role === "user" ? userMessage(msg) : agentMessage(msg, flash));
    });
  }

  function unauthorized(err) {
    if (err instanceof ApiError && err.status === 401) {
      onLocked();
      return true;
    }
    return false;
  }

  async function fetchList() {
    try {
      const data = await api("/api/chat");
      chats = data.chats || [];
      running = data.running || [];
    } catch (err) {
      unauthorized(err);
      return;
    }
    paintList();
    if (openId !== "") paintHead();
  }

  function closeStream() {
    if (source) source.close();
    source = null;
  }

  function apply(name, data) {
    if (name === "state" && missedAnswer(view, data)) {
      load(openId);
      return;
    }
    const before = view;
    view = reduceChat(view, name, data);
    if (name === "message") {
      appendMessage(data);
    } else if (name === "state" || name === "delta" || name === "activity") {
      scheduleLive();
    }
    if (name === "done") {
      paintLive();
      fetchList();
    }
    if (before.running !== view.running) paintHead();
    paintComposer();
    paintNotice();
  }

  function openStream(id) {
    closeStream();
    const stream = new EventSource(`/api/chat/events?id=${encodeURIComponent(id)}`);
    source = stream;
    for (const name of EVENTS) {
      stream.addEventListener(name, (e) => {
        if (source !== stream || openId !== id) return;
        try {
          apply(name, JSON.parse(e.data));
        } catch {
          flash("Chat sent something unreadable.", "flake");
        }
      });
    }
    stream.addEventListener("locked", () => onLocked());
    stream.onerror = async () => {
      if (source !== stream || stream.readyState !== EventSource.CLOSED) return;
      const status = await api("/api/auth/status").catch(() => null);
      if (status && !status.unlocked) onLocked();
    };
  }

  async function load(id) {
    loadSeq += 1;
    const seq = loadSeq;
    let data;
    try {
      data = await api(`/api/chat/messages?id=${encodeURIComponent(id)}`);
    } catch (err) {
      if (unauthorized(err) || seq !== loadSeq) return;
      notice = err instanceof ApiError && err.status === 404 ? "That chat no longer exists." : err.message;
      if (err instanceof ApiError && err.status === 404) closeConversation();
      paintNotice();
      return;
    }
    if (seq !== loadSeq || openId !== id) return;
    notice = "";
    view = loadView(data);
    conv.classList.add("loaded");
    paintAll();
    openStream(id);
  }

  function saveDraft() {
    if (openId === "") return;
    if (input.value === "") drafts.delete(openId);
    else drafts.set(openId, input.value);
  }

  function showConversation(id) {
    saveDraft();
    openId = id;
    notice = "";
    view = emptyView();
    conv.classList.remove("loaded");
    root.classList.add("open");
    input.value = drafts.get(id) || "";
    growInput();
    paintList();
    paintAll();
    syncHeader();
    if (!touch.matches) input.focus();
    load(id);
  }

  function openChat(id) {
    if (id !== openId) showConversation(id);
  }

  function closeConversation() {
    saveDraft();
    loadSeq += 1;
    closeStream();
    openId = "";
    view = emptyView();
    live = null;
    root.classList.remove("open");
    paintList();
    fetchList();
  }

  async function newChat() {
    newButton.disabled = true;
    try {
      const data = await api("/api/chat/new", {});
      await fetchList();
      showConversation(data.chat.id);
    } catch (err) {
      if (!unauthorized(err)) flash(err.message);
    } finally {
      newButton.disabled = false;
    }
  }

  function setChips(id, action) {
    chipsByChat.set(id, reduceChips(chipsOf(id), action));
    if (chipsOf(id).length === 0) chipsByChat.delete(id);
    if (id !== openId) return;
    paintChips();
    paintComposer();
  }

  async function startUpload(id, chipId) {
    const file = filesByChip.get(chipId);
    if (!file) return;
    try {
      const done = await uploadFile(file);
      filesByChip.delete(chipId);
      setChips(id, { type: "done", id: chipId, file: done });
    } catch (err) {
      if (unauthorized(err)) return;
      setChips(id, { type: "fail", id: chipId, error: uploadErrorText(err) });
    }
  }

  function addFiles(files) {
    if (openId === "" || files.length === 0) return;
    const id = openId;
    const checked = precheck(files, chipsOf(id).length);
    notice = checked.message;
    paintNotice();
    for (const file of checked.accepted) {
      const chip = chipFor(newChipId(), file);
      filesByChip.set(chip.id, file);
      setChips(id, { type: "add", id: chip.id, chip });
      startUpload(id, chip.id);
    }
  }

  function retryChip(id, chipId) {
    setChips(id, { type: "retry", id: chipId });
    startUpload(id, chipId);
  }

  function removeChip(id, chipId) {
    filesByChip.delete(chipId);
    setChips(id, { type: "remove", id: chipId });
    if (id === openId) input.focus();
  }

  async function send() {
    const text = input.value;
    const chips = chipsOf(openId);
    const state = composeState(text, chips);
    if (!state.canSend || view.running || sending || openId === "") return;
    const id = openId;
    const body = text.replace(/\r\n?/g, "\n");
    const attachments = attachmentsFor(chips);
    const before = view;
    sending = true;
    notice = "";
    view = sentView(view, body, new Date().toISOString(), attachments);
    drafts.delete(id);
    chipsByChat.delete(id);
    input.value = "";
    growInput();
    appendMessage(view.messages[view.messages.length - 1]);
    scrollEl.scrollTop = scrollEl.scrollHeight;
    paintHead();
    paintChips();
    paintComposer();
    paintNotice();
    try {
      await api("/api/chat/send", attachments.length === 0 ? { id, text: body } : { id, text: body, attachments });
    } catch (err) {
      sending = false;
      if (unauthorized(err)) return;
      if (openId === id) {
        view = before;
        notice = sendFailure(err);
        chipsByChat.set(id, chips);
        if (input.value === "") input.value = body;
        growInput();
        paintAll();
        if (err instanceof ApiError && err.status === 409) load(id);
      }
      return;
    }
    sending = false;
    for (const chip of chips) filesByChip.delete(chip.id);
    paintComposer();
    fetchList();
  }

  async function stop() {
    try {
      await api("/api/chat/stop", { id: openId });
    } catch (err) {
      if (!unauthorized(err)) flash(err.message);
    }
  }

  async function confirmDelete(id) {
    const info = chats.find((c) => c.id === id);
    const title = info && info.title !== "" ? info.title : "this chat";
    const picked = await sheet.show({ title: "Delete chat?", body: h("p", { text: `${title} and its messages are removed from broker-web. The agent's own transcript is kept.` }), buttons: [{ label: "Delete chat", value: true, tone: "fail" }] });
    if (picked !== true) return;
    try {
      await api("/api/chat/delete", { id });
    } catch (err) {
      if (!unauthorized(err)) flash(err.message);
      return;
    }
    if (openId === id) closeConversation();
    else fetchList();
  }

  input.addEventListener("input", () => {
    saveDraft();
    growInput();
    paintComposer();
  });
  input.addEventListener("keydown", (e) => {
    if (!enterSends(e, touch.matches)) return;
    e.preventDefault();
    send();
  });
  input.addEventListener("paste", (e) => {
    const intent = pasteIntent(e.clipboardData);
    if (intent.kind !== "files") return;
    e.preventDefault();
    addFiles(intent.files);
  });
  picker.addEventListener("change", () => {
    const files = transferFiles(picker);
    picker.value = "";
    addFiles(files);
  });
  conv.addEventListener("dragenter", (e) => {
    if (openId === "" || !carriesFiles(e.dataTransfer)) return;
    e.preventDefault();
    dragDepth += 1;
    conv.classList.add("drop");
  });
  conv.addEventListener("dragover", (e) => {
    if (openId === "" || !carriesFiles(e.dataTransfer)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = "copy";
  });
  conv.addEventListener("dragleave", (e) => {
    if (!carriesFiles(e.dataTransfer)) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) conv.classList.remove("drop");
  });
  conv.addEventListener("drop", (e) => {
    if (openId === "" || !carriesFiles(e.dataTransfer)) return;
    e.preventDefault();
    dragDepth = 0;
    conv.classList.remove("drop");
    addFiles(transferFiles(e.dataTransfer));
  });
  window.addEventListener("resize", () => {
    if (!active) return;
    syncHeader();
    growInput();
  });
  document.addEventListener("visibilitychange", () => {
    if (active && !document.hidden && openId !== "") load(openId);
  });

  function activate() {
    active = true;
    syncHeader();
    fetchList();
    clearInterval(pollTimer);
    pollTimer = setInterval(fetchList, POLL_MS);
    if (openId !== "") load(openId);
  }

  function deactivate() {
    active = false;
    clearInterval(pollTimer);
    pollTimer = null;
    loadSeq += 1;
    closeStream();
  }

  function reset() {
    deactivate();
    drafts.clear();
    chipsByChat.clear();
    filesByChip.clear();
    chats = [];
    running = [];
    openId = "";
    view = emptyView();
    live = null;
    notice = "";
    conv.classList.remove("loaded");
    root.classList.remove("open");
    input.value = "";
    replaceChildren(messagesEl);
    replaceChildren(listRows);
  }

  return { root, activate, deactivate, reset };
}
