import { ApiError, api } from "./api.js";
import { allowCredentialsShape, b64urlToBytes, bytesToB64url, clientErrorBody, gestureCredential, gestureProbe, isFastRefusal, prefetcher, releaseFocus } from "./lib.js";

function creationOptions(publicKey) {
  return {
    ...publicKey,
    challenge: b64urlToBytes(publicKey.challenge),
    user: { ...publicKey.user, id: b64urlToBytes(publicKey.user.id) },
    excludeCredentials: (publicKey.excludeCredentials || []).map((c) => ({ ...c, id: b64urlToBytes(c.id) })),
  };
}

function requestOptions(publicKey) {
  return {
    ...publicKey,
    challenge: b64urlToBytes(publicKey.challenge),
    allowCredentials: (publicKey.allowCredentials || []).map((c) => ({ ...c, id: b64urlToBytes(c.id) })),
  };
}

function assertionBody(cred) {
  const r = cred.response;
  return {
    id: cred.id,
    rawId: bytesToB64url(cred.rawId),
    type: cred.type,
    response: {
      authenticatorData: bytesToB64url(r.authenticatorData),
      clientDataJSON: bytesToB64url(r.clientDataJSON),
      signature: bytesToB64url(r.signature),
      userHandle: r.userHandle ? bytesToB64url(r.userHandle) : "",
    },
  };
}

const LOGIN_KEY = "login";
const INPUT_KEY = "input";
const loginOptions = prefetcher(() => api("/api/auth/login/begin", {}));
const inputOptions = prefetcher(() => api("/api/input/begin", {}));

let askContinue = () => Promise.reject(new Error("no continue prompt installed"));

export function setContinuePrompt(prompt) {
  askContinue = prompt;
}

function report(phase, err, prefetched, via, probe) {
  if (err instanceof ApiError) return;
  api("/api/auth/client-error", clientErrorBody(phase, err, prefetched, via, probe)).catch(() => null);
}

function withGesture(source, key, phase, { retryRefusals = false } = {}) {
  const ready = source.peek(key);
  let refusedFast = false;
  let refusedSlow = false;
  return gestureCredential({
    ready,
    load: () => source.start(key),
    askContinue: (run, copy) => askContinue(run, copy),
    shouldFallback: () => refusedFast,
    shouldRetry: retryRefusals ? (err) => refusedSlow && err?.name === "NotAllowedError" : undefined,
    get: async (options, via) => {
      source.consume(key);
      const probe = gestureProbe(globalThis.document, globalThis.navigator);
      const optionsInfo = { optionsAgeMs: source.ageOf(options), ...allowCredentialsShape(options.publicKey) };
      try {
        return { cred: await navigator.credentials.get({ publicKey: requestOptions(options.publicKey) }), via };
      } catch (err) {
        const fields = { ...probe(), ...optionsInfo };
        const fast = isFastRefusal(err, fields.elapsedMs);
        refusedFast = via === "tap" && fast;
        refusedSlow = err?.name === "NotAllowedError" && !fast;
        report(phase, err, ready !== undefined, via, refusedFast ? { ...fields, fallback: "continue" } : fields);
        if (err && err.name === "NotAllowedError") source.start(key, true).catch(() => null);
        throw err;
      }
    },
  });
}

async function ceremonyCall(phase, run) {
  try {
    return await run();
  } catch (err) {
    report(phase, err);
    throw err;
  }
}

export function clearPrefetch() {
  loginOptions.clear();
  inputOptions.clear();
}

export function prefetchLogin(force = false) {
  loginOptions.start(LOGIN_KEY, force).catch(() => null);
}

export function prefetchInput(force = false) {
  inputOptions.start(INPUT_KEY, force).catch(() => null);
}

export async function unlock() {
  const { cred, via } = await withGesture(loginOptions, LOGIN_KEY, "login");
  await api("/api/auth/login/finish", { ...assertionBody(cred), via });
}

export async function inputStepUp() {
  releaseFocus(globalThis.document);
  const { cred, via } = await withGesture(inputOptions, INPUT_KEY, "input", { retryRefusals: true });
  await api("/api/input/finish", { ...assertionBody(cred), via });
}

export function terminalTicket({ machine, pane, mode, replace }) {
  return api("/api/terminal/ticket", { machine, pane, mode, replace });
}

export async function enroll(code, label) {
  const options = await api("/api/enroll/begin", { code, label });
  const cred = await ceremonyCall("enroll", () => navigator.credentials.create({ publicKey: creationOptions(options.publicKey) }));
  const r = cred.response;
  await api("/api/enroll/finish", {
    id: cred.id,
    rawId: bytesToB64url(cred.rawId),
    type: cred.type,
    response: {
      attestationObject: bytesToB64url(r.attestationObject),
      clientDataJSON: bytesToB64url(r.clientDataJSON),
      transports: r.getTransports ? r.getTransports() : [],
    },
  });
}
