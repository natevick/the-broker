import { h, replaceChildren } from "./dom.js";
import { passkeyMessage } from "./lib.js";
import { enroll } from "./passkey.js";
import { trackViewport } from "./viewport.js";

trackViewport();

const root = document.getElementById("enroll");
const code = h("input", { id: "code", class: "input", autocomplete: "one-time-code", autocapitalize: "characters", autocorrect: "off", spellcheck: "false", enterkeyhint: "next" });
const label = h("input", { id: "label", class: "input", autocomplete: "off", enterkeyhint: "done", value: "this device" });
const message = h("p", { class: "msg", role: "status" });
const button = h("button", { class: "btn primary unlock", type: "button", text: "Enroll passkey" });

button.addEventListener("click", async () => {
  button.disabled = true;
  message.className = "msg";
  message.textContent = "";
  try {
    await enroll(code.value, label.value);
    message.className = "msg tone-pass";
    message.textContent = "Passkey enrolled. Open the app and unlock.";
  } catch (err) {
    message.className = "msg tone-fail";
    message.textContent = passkeyMessage(err);
  } finally {
    button.disabled = false;
  }
});

replaceChildren(
  root,
  h("img", { class: "lock-mark", src: "/icon.svg", alt: "", width: "64", height: "64" }),
  h("h1", { class: "lock-title", text: "ENROLL" }),
  h("p", { class: "dim", text: "Run broker-web enroll on the host and type the code it prints." }),
  h("label", { class: "field", for: "code" }, h("span", { class: "dim", text: "Code" }), code),
  h("label", { class: "field", for: "label" }, h("span", { class: "dim", text: "Label for this device" }), label),
  button,
  message,
  h("p", {}, h("a", { href: "/", text: "back to the app" })),
);
