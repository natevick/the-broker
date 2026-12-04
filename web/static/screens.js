import { alertsChipLabel } from "./alertslib.js";
import { h, icon } from "./dom.js";
import { ACTIVITY_FILTERS, BYPASS_CHIPS, DURATION_CHIPS, centerOffset, durationChip, grantClock, relTime, scrollEdges, sessionGroups, sessionHeadline, splitGrants, stateWord } from "./lib.js";
import { newSessionAvailable } from "./newsession.js";
import { APPROVAL_TUI_AGENT, approvalsForPane, muxName, stateTone } from "./termlib.js";
import { chip } from "./views.js";

export function pageHead(title, ...actions) {
  return h("div", { class: "phead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "❯" }), h("h1", { class: "ptitle", text: title }), h("span", { class: "grow" }), ...actions);
}

export function durationPicker({ value, onChange, disabled = false, label = "Duration", chips = DURATION_CHIPS }) {
  let current = value;
  let customOpen = durationChip(value) === "custom";
  const buttons = chips.map((c) =>
    h("button", {
      class: "btn chipbtn",
      type: "button",
      text: c.label,
      disabled,
      onclick: () => {
        customOpen = false;
        current = c.wire;
        paint();
        onChange(c.wire);
      },
    }),
  );
  const input = h("input", { class: "input", placeholder: "90m, 2d, 45m …", maxlength: "32", autocomplete: "off", spellcheck: "false", "aria-label": `${label}, custom`, disabled });
  const customButton = h("button", {
    class: "btn chipbtn",
    type: "button",
    text: "custom",
    disabled,
    onclick: () => {
      customOpen = true;
      paint();
      input.focus();
    },
  });
  input.addEventListener("input", () => {
    current = input.value;
    onChange(current);
  });
  function paint() {
    chips.forEach((c, i) => buttons[i].setAttribute("aria-pressed", String(!customOpen && current === c.wire)));
    customButton.setAttribute("aria-pressed", String(customOpen));
    input.hidden = !customOpen;
  }
  if (customOpen) input.value = value;
  paint();
  const el = h("div", { class: "duration" }, h("div", { class: `chips chips-${chips.length + 1}`, role: "group", "aria-label": label }, buttons, customButton), input);
  return {
    el,
    set(next) {
      current = next;
      customOpen = durationChip(next) === "custom";
      if (customOpen) input.value = next;
      paint();
    },
  };
}

function sessionRow(p, ctx, data, selected) {
  const waiting = approvalsForPane(ctx.pending, p.machine, p.pane, data.approvalMachines);
  const { name, sub } = sessionHeadline(p);
  const muted = p.agent === APPROVAL_TUI_AGENT;
  let timer = null;
  let held = false;
  const stop = () => {
    clearTimeout(timer);
    timer = null;
  };
  const main = h(
    "button",
    { class: `srow state-${p.state}${muted ? " muted" : ""}`, type: "button", "aria-label": `Open the terminal for ${name}` },
    h("span", { class: `sq tone-${stateTone(p.state)}`, "aria-hidden": "true" }),
    h(
      "span",
      { class: "smain" },
      h("span", { class: "sline" }, h("span", { class: "sname1", text: name }), waiting.length > 0 ? h("span", { class: "sasks" }, chip(String(waiting.length), "count"), waiting.length === 1 ? " ask" : " asks") : null),
      sub ? h("span", { class: "stitle", text: sub }) : null,
      h("span", { class: "smeta" }, h("span", { class: `tone-${stateTone(p.state)}`, text: stateWord(p.state) }), ` · ${p.agent} · ${p.machine === "" ? "local" : p.machine} ${p.pane}`),
    ),
  );
  main.addEventListener("pointerdown", () => {
    held = false;
    timer = setTimeout(() => {
      held = true;
      ctx.actions.sessionDetail(p);
    }, 550);
  });
  for (const name of ["pointerup", "pointerleave", "pointercancel"]) main.addEventListener(name, stop);
  main.addEventListener("click", (e) => {
    if (held) {
      held = false;
      e.preventDefault();
      return;
    }
    ctx.actions.openPane(p);
  });
  const info = h("button", { class: "btn icon info", type: "button", "aria-label": `Details for ${name}`, onclick: () => ctx.actions.sessionDetail(p) }, icon("info", 18));
  return h("div", { class: `srow-wrap${selected ? " selected" : ""}` }, main, info);
}

export function sessionsView(data, ctx) {
  const groups = sessionGroups(data);
  const refresh = h("button", { class: "btn icon slim", type: "button", "aria-label": "Refresh sessions", onclick: () => ctx.actions.refreshSessions() }, icon("refresh", 18));
  const add = newSessionAvailable(data) ? h("button", { class: "btn slim primary", type: "button", onclick: () => ctx.actions.newSession() }, icon("plus", 16), h("span", { text: "New" })) : null;
  const nodes = [pageHead("Sessions", add, refresh)];
  if (groups.length === 0) nodes.push(h("p", { class: "empty dim", text: "No agent sessions are running." }));
  let index = 0;
  for (const g of groups) {
    const label = g.machine === "" ? "local" : g.machine;
    const rows = g.rows.map((p) => sessionRow(p, ctx, data, index++ === ctx.selectedIndex));
    nodes.push(h("section", { class: "sgroup", "aria-label": g.title }, h("h2", { class: "ghead", text: `# ${g.title}` }), g.error ? h("div", { class: "srow-error tone-fail", role: "alert", title: g.error, text: `${label} — unreachable` }) : null, rows));
  }
  return nodes;
}

function grantRow(g, ctx, inactive) {
  const clock = grantClock(g.expiresAt, ctx.nowMs);
  const shown = g.creds.slice(0, 3);
  const row = h(
    "button",
    { class: `grant-row${inactive ? " inactive" : ""}`, type: "button", "aria-label": `Grant ${g.id}`, onclick: () => ctx.actions.openGrant(g) },
    h(
      "span",
      { class: "gmain" },
      h("span", { class: "pat", text: g.match }),
      h("span", { class: "gmeta" }, chip(g.scope, g.pinned ? "" : "ctx"), shown.map((c) => chip(c)), g.creds.length > shown.length ? chip(`+${g.creds.length - shown.length}`) : null, h("span", { class: "dim", text: `${g.uses} use${g.uses === 1 ? "" : "s"}` })),
    ),
    inactive ? h("span", { class: "dim gclock", text: g.ended ? "ended" : clock.text }) : h("span", { class: `expiry gclock tone-${clock.tone}`, "data-expires": g.expiresAt === null ? "" : String(g.expiresAt), text: clock.text }),
  );
  return row;
}

export function grantsView(snap, ctx) {
  const { active, inactive } = splitGrants(snap.grants, ctx.nowMs);
  const add = h("button", { class: "btn slim primary", type: "button", onclick: () => ctx.actions.newGrant() }, icon("plus", 16), h("span", { text: "New" }));
  const title = active.length === 0 ? "No grants active" : `${active.length} grant${active.length === 1 ? "" : "s"} active`;
  const nodes = [pageHead(title, add)];
  if (snap.grants.length === 0) nodes.push(h("p", { class: "empty dim", text: "Nothing is skipping approval." }));
  if (active.length > 0) nodes.push(h("section", { class: "glist", "aria-label": "Active grants" }, active.map((g) => grantRow(g, ctx, false))));
  if (inactive.length > 0) nodes.push(h("section", { class: "glist", "aria-label": "Inactive grants" }, h("h2", { class: "ghead", text: "# INACTIVE" }), inactive.map((g) => grantRow(g, ctx, true))));
  return nodes;
}

function paintEdges(row) {
  const edges = scrollEdges(row.scrollLeft, row.clientWidth, row.scrollWidth);
  row.classList.toggle("at-start", edges.start);
  row.classList.toggle("at-end", edges.end);
}

// revealFilter runs once the controls are on the page: on a phone the filter
// chips are one row that scrolls, so the chosen chip is brought to the middle
// and the faded edges are set.
export function revealFilter(controls) {
  const row = controls.querySelector(".chips.filters");
  const on = row && row.querySelector('[aria-pressed="true"]');
  if (!row) return;
  if (on) row.scrollLeft = centerOffset(on.offsetLeft - row.offsetLeft, on.offsetWidth, row.clientWidth, row.scrollWidth);
  paintEdges(row);
}

export function activityControls(filter, ctx) {
  const chips = h(
    "div",
    { class: "chips filters", role: "group", "aria-label": "Filter activity" },
    ACTIVITY_FILTERS.map((f) =>
      h("button", {
        class: "btn chipbtn",
        type: "button",
        text: f.id === "alerts" ? alertsChipLabel(f.label, ctx.unread) : f.label,
        "aria-pressed": String(filter.kind === f.id),
        onclick: () => ctx.setKind(f.id),
      }),
    ),
  );
  chips.addEventListener("scroll", () => paintEdges(chips), { passive: true });
  const search = h("input", { class: "input", type: "search", value: filter.q, placeholder: "Search command, session, grant", autocomplete: "off", spellcheck: "false", enterkeyhint: "search", "aria-label": "Search activity" });
  search.addEventListener("input", () => ctx.setQuery(search.value));
  return h("div", { class: "afilters" }, chips, filter.kind === "repeats" || filter.kind === "alerts" ? null : search);
}

export function activityRows(rows, nowMs) {
  if (rows.length === 0) return [h("p", { class: "empty dim", text: "No activity." })];
  return rows
    .slice()
    .reverse()
    .map((row) => {
      if (row.raw) return h("article", { class: "entry" }, h("div", { class: "dim", text: row.raw }));
      const cmd = h("button", { class: "entry-cmd", type: "button", "aria-expanded": "false", text: row.command });
      cmd.addEventListener("click", () => {
        const open = cmd.getAttribute("aria-expanded") !== "true";
        cmd.setAttribute("aria-expanded", String(open));
      });
      const when = row.timestamp ? h("time", { class: "etime dim", datetime: row.timestamp, title: row.timestamp, text: relTime(row.timestamp, nowMs) }) : null;
      return h(
        "article",
        { class: "entry" },
        h("div", { class: "entry-head" }, h("span", { class: `eglyph tone-${row.tone}`, "aria-hidden": "true", text: row.glyph }), cmd, when),
        row.decision || row.session ? h("div", { class: "entry-sub" }, row.decision ? h("span", { text: row.decision }) : null, row.session ? chip(`${row.session}${row.sessionStatus === "verified" ? " ✓" : row.sessionStatus === "mismatch" ? " ✗" : " ?"}`, row.sessionStatus === "mismatch" ? "bad" : row.sessionStatus === "verified" ? "ok" : "warn") : null) : null,
        row.tail ? h("div", { class: `entry-tail${row.failed ? " tone-fail" : " dim"}`, text: row.tail }) : null,
      );
    });
}

function segButton(label, mode, current, offline, onclick) {
  return h("button", { class: `btn segbtn mode-${mode}`, type: "button", text: label, "aria-pressed": String(current === mode), disabled: offline, onclick });
}

export function settingsView(snap, ctx) {
  const current = snap.mode.mode;
  const offline = ctx.brokerOffline;
  const picker = durationPicker({ value: ctx.modeDuration, onChange: (v) => ctx.actions.modeDurationChanged(v), disabled: offline, label: "Bypass duration", chips: BYPASS_CHIPS });
  const bypass = h(
    "div",
    { class: "bypass-box", hidden: !ctx.bypassOpen },
    h("p", { class: "dim", text: "Commands that would ask are allowed without asking until it ends." }),
    picker.el,
    h("div", { class: "row-actions" }, h("button", { class: "btn deny", type: "button", text: "Start bypass…", disabled: offline, onclick: () => ctx.actions.setMode("bypass") })),
  );
  const countdown = h("p", { class: "mode-countdown tone-flake", "data-expires": snap.mode.expiresAt === null ? "" : String(snap.mode.expiresAt), hidden: !(current === "bypass" && snap.mode.expiresAt !== null) });
  const push = ctx.push;
  const about = ctx.about;
  const sections = [
    h(
      "section",
      { class: "setting setting-mode", "aria-label": "Mode" },
      h("h2", { class: "ghead", text: "# MODE" }),
      h("div", { class: "seg" }, segButton("NORMAL", "normal", current, offline, () => ctx.actions.setMode("normal")), segButton("BYPASS", "bypass", current, offline, () => ctx.actions.toggleBypass()), segButton("LOCKDOWN", "lockdown", current, offline, () => ctx.actions.setMode("lockdown"))),
      countdown,
      offline ? h("p", { class: "tone-fail", text: "The broker is offline. Mode cannot change." }) : null,
      snap.notice ? h("p", { class: "tone-flake", text: snap.notice }) : null,
      bypass,
    ),
    h(
      "section",
      { class: "setting setting-notify", "aria-label": "Notifications" },
      h("h2", { class: "ghead", text: "# NOTIFICATIONS" }),
      h("div", { class: "toggle-row" }, h("span", { text: "Push on this device" }), h("button", { class: "btn segbtn", type: "button", role: "switch", "aria-checked": String(push.kind === "on"), "aria-pressed": String(push.kind === "on"), text: push.kind === "on" ? "ON" : "OFF", onclick: () => ctx.actions.toggleBell() })),
      h("p", { class: "dim", role: "status", text: push.text || "Checking notifications…" }),
      h("div", { class: "row-actions" }, h("button", { class: "btn", type: "button", text: "Send test", disabled: push.kind !== "on", onclick: () => ctx.actions.sendTest() })),
      h("p", { class: "dim", text: "Notifications never contain commands. They say that something is waiting; open the app to see what." }),
    ),
    h(
      "section",
      { class: "setting setting-device", "aria-label": "Device" },
      h("h2", { class: "ghead", text: "# DEVICE" }),
      h("div", { class: "row-actions" }, h("button", { class: "btn", type: "button", onclick: () => ctx.actions.lockNow() }, icon("lock", 16), h("span", { text: "Lock now" }))),
      h("p", { class: "dim", text: "Locks after 1 h idle · 12 h max" }),
    ),
    h(
      "section",
      { class: "setting setting-about", "aria-label": "About" },
      h("h2", { class: "ghead", text: "# ABOUT" }),
      h(
        "dl",
        { class: "kv" },
        h("div", { class: "row" }, h("dt", { text: "Version" }), h("dd", { text: about ? about.version : "…" })),
        h("div", { class: "row" }, h("dt", { text: "Broker" }), h("dd", {}, chip(offline ? "offline" : "connected", offline ? "bad" : "ok"))),
        h("div", { class: "row" }, h("dt", { text: muxName(about && about.mux) }), h("dd", {}, ["local", ...(about ? about.machines : [])].map((m) => chip(m, about && about.approvalMachines.includes(m) ? "ok" : "")))),
      ),
    ),
  ];
  return [pageHead("Settings"), h("div", { class: "settings-grid" }, sections)];
}
