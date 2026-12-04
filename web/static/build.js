export const RELOAD_KEY = "broker-web-reloaded-build";
const BUILD_PATTERN = /^[0-9a-f]{12}$/;

export function metaBuild(doc) {
  const el = doc.querySelector('meta[name="broker-build"]');
  const value = el ? el.getAttribute("content") : "";
  return BUILD_PATTERN.test(value) ? value : "";
}

export function buildAction({ own, server, reloadedFor, busy }) {
  if (own === "" || typeof server !== "string" || !BUILD_PATTERN.test(server) || server === own) return "none";
  if (busy || reloadedFor === server) return "banner";
  return "reload";
}

export function createBuildWatch({ own, storage, busy, reload, toast, banner }) {
  let latest = "";
  let reloading = false;

  function recordReload(id) {
    try {
      storage.setItem(RELOAD_KEY, id);
      return true;
    } catch {
      return false;
    }
  }

  function reloadedFor() {
    try {
      return storage.getItem(RELOAD_KEY);
    } catch {
      return latest;
    }
  }

  function check() {
    if (reloading) return;
    const action = buildAction({ own, server: latest, reloadedFor: reloadedFor(), busy: busy() });
    if (action === "reload" && recordReload(latest)) {
      reloading = true;
      banner(false);
      toast("Updated, reloading");
      reload();
      return;
    }
    banner(action !== "none");
  }

  return {
    seen(server) {
      latest = typeof server === "string" ? server : "";
      check();
    },
    recheck() {
      if (latest !== "") check();
    },
  };
}
