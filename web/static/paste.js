import { h } from "./dom.js";
import { sheet } from "./sheet.js";

// readClipboard asks the browser for the clipboard's text. It needs a tap
// behind it and may be missing or refused, as in an insecure context or after
// a denied prompt; the caller then falls back to pasteSheet.
export async function readClipboard() {
  const clip = navigator.clipboard;
  if (!clip || typeof clip.readText !== "function") return { ok: false };
  try {
    return { ok: true, text: await clip.readText() };
  } catch {
    return { ok: false };
  }
}

// pasteSheet is the fallback: a box the person pastes into with the system's
// own paste, then Send. It resolves with the text, or null if cancelled.
export async function pasteSheet() {
  const area = h("textarea", { class: "input paste-area", rows: "5", placeholder: "Paste here", "aria-label": "Paste here", autocomplete: "off", autocapitalize: "off", spellcheck: "false" });
  const answer = sheet.show({
    title: "Paste",
    body: [h("p", { class: "dim", text: "The clipboard could not be read directly. Paste into the box, then Send." }), area],
    buttons: [{ label: "Send", value: true, tone: "phos" }],
  });
  area.focus();
  return (await answer) === true ? area.value : null;
}
