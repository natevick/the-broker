import { keyboardOpen, viewportVars } from "./lib.js";

const NAMES = ["--vvh", "--vvtop", "--kb"];

export function trackViewport(onKeyboard) {
  const vv = window.visualViewport;
  if (!vv) return;
  const root = document.documentElement.style;
  let frame = 0;
  let reveal = false;
  const apply = () => {
    frame = 0;
    const vars = viewportVars(window.innerHeight, vv);
    for (const name of NAMES) {
      if (vars) root.setProperty(name, vars[name]);
      else root.removeProperty(name);
    }
    const open = keyboardOpen(vars);
    if (document.documentElement.classList.contains("kb-open") !== open) {
      document.documentElement.classList.toggle("kb-open", open);
      if (onKeyboard) onKeyboard();
    }
    // Only bring the focused field into view when the keyboard opens or focus
    // moves. A plain viewport scroll, such as the user reading or panning while
    // zoomed, must not pull the page back to the field.
    if (!reveal || vars === null) return;
    reveal = false;
    const el = document.activeElement;
    if (el && el.matches("input, textarea, select") && !el.closest(".term-screen")) el.scrollIntoView({ block: "nearest" });
  };
  const schedule = (withReveal) => () => {
    if (withReveal) reveal = true;
    if (frame === 0) frame = requestAnimationFrame(apply);
  };
  vv.addEventListener("resize", schedule(true));
  vv.addEventListener("scroll", schedule(false));
  document.addEventListener("focusin", schedule(true));
  apply();
}
