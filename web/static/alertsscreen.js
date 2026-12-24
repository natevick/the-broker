import { h } from "./dom.js";
import { chip } from "./views.js";
import { alertAgeText, alertSessionText, alertSessionTone, codeExpiryText, newestFirst } from "./alertslib.js";

function linkRow(d) {
  const target = d.link
    ? h("a", { class: "devlink", href: d.url, target: "_blank", rel: "noopener noreferrer", text: d.url })
    : h("span", { class: "devurl", text: d.url });
  return h("div", { class: "devurlrow" }, target);
}

function cardHeader(label, d, nowMs) {
  return h("header", { class: "rhead" }, chip(label, "kind"), h("span", { class: "rid", text: d.session }), h("span", { class: "grow" }), h("span", { class: "dim", text: codeExpiryText(d.expiresAt, nowMs) }));
}

function signInCard(d, ctx) {
  const send = (event) => {
    event.preventDefault();
    ctx.sendCode(d.id);
  };
  return h(
    "article",
    { class: "card devcode", "aria-label": "gcloud sign-in", "data-devcode": d.id },
    cardHeader("GCLOUD LOGIN", d, ctx.nowMs),
    h("p", { class: "dim", text: "Open the link, sign in as yourself, then paste the verification code Google shows you." }),
    linkRow(d),
    h("form", { class: "devcode-form", onsubmit: send }, ctx.codeInput(d.id), h("button", { class: "btn slim", type: "submit", disabled: ctx.frozen || ctx.codeBusy.has(d.id), text: "Send code" })),
  );
}

function deviceCard(d, nowMs) {
  return h(
    "article",
    { class: "card devcode", "aria-label": `AWS device code for ${d.session}`, "data-devcode": d.id },
    cardHeader("DEVICE CODE", d, nowMs),
    h("p", { class: "dim", text: "Open the link and enter this code to finish the AWS SSO login." }),
    h("pre", { class: "code devcode-code", text: d.code }),
    linkRow(d),
  );
}

function alertCard(a, ctx) {
  const card = h("article", { class: `card alert${a.read ? " read" : ""}`, "aria-label": `Alert ${a.id}${a.read ? ", read" : ""}`, "data-alert": a.id });
  const age = alertAgeText(a.at, ctx.nowMs);
  card.append(
    h("header", { class: "rhead" }, chip("FROM AGENT", "kind"), chip(alertSessionText(a), alertSessionTone(a)), h("span", { class: "grow" }), h("span", { class: "dim", text: age })),
    h("div", { class: "alert-text", text: a.text }),
  );
  const idle = !ctx.busy.has(a.id);
  card.append(
    h(
      "div",
      { class: "row-actions" },
      a.read ? null : h("button", { class: "btn slim", type: "button", disabled: ctx.frozen || !idle, text: "Dismiss", onclick: () => ctx.dismiss(a) }),
      h("button", { class: "btn slim", type: "button", disabled: !idle, text: "New session", onclick: () => ctx.newSession(a) }),
      h("button", { class: "btn slim", type: "button", disabled: !idle, text: "Send to session", onclick: () => ctx.send(a) }),
    ),
  );
  return card;
}

export function alertsView(alerts, deviceCodes, ctx) {
  const nodes = [];
  const signIns = deviceCodes.filter((d) => d.kind === "gcp-login");
  const codes = deviceCodes.filter((d) => d.kind !== "gcp-login");
  if (signIns.length > 0) {
    nodes.push(h("section", { class: "devcodes", "aria-label": "gcloud sign-in" }, h("h2", { class: "qhead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "[sign-in]" }), chip(String(signIns.length), "count")), signIns.map((d) => signInCard(d, ctx))));
  }
  if (codes.length > 0) {
    nodes.push(h("section", { class: "devcodes", "aria-label": "AWS device codes" }, h("h2", { class: "qhead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "[device codes]" }), chip(String(codes.length), "count")), codes.map((d) => deviceCard(d, ctx.nowMs))));
  }
  if (alerts.error) {
    nodes.push(h("p", { class: "empty tone-fail", role: "alert", text: alerts.error }), h("div", { class: "row-actions" }, h("button", { class: "btn", type: "button", text: "Try again", onclick: () => ctx.reload() })));
    return nodes;
  }
  if (!alerts.loaded) {
    nodes.push(h("p", { class: "empty dim", text: "Loading alerts…" }));
    return nodes;
  }
  if (alerts.items.length === 0) {
    nodes.push(h("p", { class: "empty dim", text: "No alerts." }));
    return nodes;
  }
  const unread = alerts.items.filter((a) => !a.read).length;
  nodes.push(
    h(
      "section",
      { class: "alerts", "aria-label": "Alerts from the agent" },
      h("h2", { class: "qhead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "[alerts]" }), chip(String(unread), "count"), h("span", { class: "dim", text: `${alerts.items.length} kept` })),
      h("p", { class: "psub dim", text: "Written by the agent from data it does not control. Shown as plain text. Starting a session or sending one to a session needs your confirm." }),
      newestFirst(alerts.items).map((a) => alertCard(a, ctx)),
    ),
  );
  return nodes;
}
