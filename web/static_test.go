package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func staticFiles(t *testing.T, suffixes ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := fs.WalkDir(embeddedStatic, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(path, "static/vendor/") {
			return err
		}
		for _, s := range suffixes {
			if strings.HasSuffix(path, s) {
				raw, err := embeddedStatic.ReadFile(path)
				out[strings.TrimPrefix(path, "static/")] = string(raw)
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no embedded files matching %v", suffixes)
	}
	return out
}

func TestFrontendNeverUsesHTMLSinks(t *testing.T) {
	banned := regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|srcdoc|\beval\s*\(|new\s+Function|setTimeout\(\s*["'` + "`" + `]|setInterval\(\s*["'` + "`" + `]|setAttribute\(\s*["'](style|on)|createContextualFragment|DOMParser|\.html\(`)
	inlineStyleProp := regexp.MustCompile(`\bstyle\s*:`)
	for name, src := range staticFiles(t, ".js") {
		if loc := banned.FindStringIndex(src); loc != nil {
			t.Fatalf("%s uses a forbidden sink: %q", name, src[loc[0]:loc[1]])
		}
		if inlineStyleProp.MatchString(src) {
			t.Fatalf("%s sets an inline style attribute through h()", name)
		}
	}
}

func TestHTMLHasNoInlineScriptStyleOrHandlers(t *testing.T) {
	inlineScript := regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>`)
	srcOnly := regexp.MustCompile(`(?i)<script\s[^>]*\bsrc=`)
	handler := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	styleAttr := regexp.MustCompile(`(?i)\sstyle\s*=|<style[\s>]`)
	javascriptURL := regexp.MustCompile(`(?i)javascript:`)
	for name, src := range staticFiles(t, ".html") {
		for _, tag := range inlineScript.FindAllString(src, -1) {
			if !srcOnly.MatchString(tag) {
				t.Fatalf("%s has an inline script: %s", name, tag)
			}
		}
		if handler.MatchString(src) || styleAttr.MatchString(src) || javascriptURL.MatchString(src) {
			t.Fatalf("%s has an inline handler, style, or javascript: URL", name)
		}
	}
}

func TestStaticAssetsFetchNothingExternal(t *testing.T) {
	external := regexp.MustCompile(`(?i)(https?:)?//[a-z0-9.-]+\.[a-z]{2,}`)
	allowed := "http://www.w3.org/2000/svg"
	for name, src := range staticFiles(t, ".html", ".js", ".css", ".webmanifest", ".svg") {
		cleaned := strings.ReplaceAll(src, allowed, "")
		if m := external.FindString(cleaned); m != "" {
			t.Fatalf("%s references an external origin: %s", name, m)
		}
		if strings.Contains(src, "@import") || strings.Contains(src, "@font-face") {
			t.Fatalf("%s fetches a font or stylesheet", name)
		}
	}
}

func TestNoControlOrFormatCharactersInSource(t *testing.T) {
	var files []string
	for _, pattern := range []string{"*.go", "static/*", "jstest/*", "../docs/web-app.md", "../docs/web-setup.md", "../deploy/broker-web.service"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	for _, f := range files {
		if info, err := os.Stat(f); err != nil || info.IsDir() || strings.HasSuffix(f, ".png") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range string(raw) {
			if r == '\n' || r == '\t' {
				continue
			}
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
				t.Fatalf("%s: byte %d holds the invisible character %U", f, i, r)
			}
		}
	}
}

func TestOnlyTheTsnetNodeAndTheAdminSocketListen(t *testing.T) {
	listen := regexp.MustCompile(`net\.Listen\(|net\.ListenTCP|ListenAndServe|ListenConfig|ListenTLS\(|\.Listen\(`)
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range sources {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, _ := os.ReadFile(f)
		for _, line := range strings.Split(string(raw), "\n") {
			if !listen.MatchString(line) {
				continue
			}
			ok := (f == "enroll.go" && strings.Contains(line, `net.Listen("unix", path)`)) ||
				(f == "node.go" && strings.Contains(line, `n.srv.ListenTLS("tcp", ":443")`)) ||
				(f == "node.go" && strings.Contains(line, "ListenTLS() (net.Listener, error)")) ||
				(f == "serve.go" && strings.Contains(line, "node.ListenTLS()"))
			if !ok {
				t.Fatalf("%s opens a listener outside the tsnet node: %s", f, strings.TrimSpace(line))
			}
		}
	}
}

func TestServiceWorkerCachesOnlyListedStaticAssets(t *testing.T) {
	files := staticFiles(t, ".js", ".html", ".css", ".webmanifest", ".svg", ".png")
	sw := files["sw.js"]
	fetchHandler := sw[strings.Index(sw, `addEventListener("fetch"`):]
	fetchHandler = fetchHandler[:strings.Index(fetchHandler, "\n});")]
	if strings.Contains(fetchHandler, "/api/") || strings.Contains(fetchHandler, "push") || strings.Contains(fetchHandler, "/enroll") || strings.Contains(fetchHandler, "POST") {
		t.Fatal("the service worker's fetch handler touches api, push, or enrollment")
	}
	if strings.Contains(sw, "/enroll") || strings.Contains(sw, "/api/") {
		t.Fatal("sw.js names an endpoint itself; endpoint use belongs in swcore.js where it is tested")
	}
	if !strings.Contains(sw, "ASSETS.includes(url.pathname)") || !strings.Contains(sw, `req.method !== "GET"`) || !strings.Contains(sw, "res.ok") {
		t.Fatal("service worker no longer restricts caching to listed GET assets")
	}
	list := regexp.MustCompile(`"(/[^"]*)"`).FindAllStringSubmatch(sw[strings.Index(sw, "ASSETS"):strings.Index(sw, "];")], -1)
	if len(list) < 8 {
		t.Fatalf("asset list %v", list)
	}
	for _, m := range list {
		name := strings.TrimPrefix(m[1], "/")
		if name == "" {
			name = "index.html"
		}
		if _, err := embeddedStatic.ReadFile("static/" + name); err != nil {
			t.Fatalf("service worker precaches %s, which is not embedded", m[1])
		}
	}
}

func TestManifestIsInstallable(t *testing.T) {
	var manifest struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Display         string `json:"display"`
		BackgroundColor string `json:"background_color"`
		ThemeColor      string `json:"theme_color"`
		Icons           []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
			Type  string `json:"type"`
		} `json:"icons"`
	}
	raw, err := embeddedStatic.ReadFile("static/manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Name == "" || manifest.ShortName == "" || manifest.StartURL != "/" || manifest.Display != "standalone" || manifest.BackgroundColor != "#282c34" || manifest.ThemeColor != "#21252b" {
		t.Fatalf("%+v", manifest)
	}
	sizes := map[string]bool{}
	for _, icon := range manifest.Icons {
		data, err := embeddedStatic.ReadFile("static" + icon.Src)
		if err != nil {
			t.Fatalf("icon %s: %v", icon.Src, err)
		}
		if icon.Type == "image/png" {
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("icon %s: %v", icon.Src, err)
			}
			sizes[icon.Sizes] = img.Bounds().Dx() == img.Bounds().Dy() && strings.HasPrefix(icon.Sizes, itoa(img.Bounds().Dx()))
		}
	}
	if !sizes["192x192"] || !sizes["512x512"] {
		t.Fatalf("need 192 and 512 png icons: %v", sizes)
	}
	if _, err := embeddedStatic.ReadFile("static/apple-touch-icon.png"); err != nil {
		t.Fatal(err)
	}
	index := staticFiles(t, ".html")["index.html"]
	containsAll(t, index, `rel="manifest"`, `rel="apple-touch-icon"`, `apple-mobile-web-app-capable`, `type="module" src="/app.js"`)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestDesignTokensAreOneDarkWithZeroRadius(t *testing.T) {
	css := staticFiles(t, ".css")["style.css"]
	for _, token := range []string{
		"--bg: #282c34", "--surface: #21252b", "--ink: #abb2bf", "--ink-3: #5c6370", "--phos: #61afef", "--pass: #98c379",
		"--fail: #e06c75", "--flake: #e5c07b", "--running: #56b6c2", "--series: #c678dd", "--line: #3e4451", "--line-2: #4b5263", "--orange: #d19a66",
	} {
		if !strings.Contains(css, token) {
			t.Fatalf("missing design token %s", token)
		}
	}
	containsAll(t, css, "border-radius: 0", "box-shadow: none", `"JetBrains Mono", ui-monospace, "SF Mono", Menlo`, "min-height: 44px", "background: var(--bg)")
	if regexp.MustCompile(`border-radius:\s*[1-9]`).MatchString(css) {
		t.Fatal("a non-zero border radius")
	}
}

func TestShellOffersTheSixTabsIncludingSessionsAndChat(t *testing.T) {
	files := staticFiles(t, ".js")
	app := files["app.js"]
	containsAll(t, app, `reconcile($("nav"), navItems(state.chat.enabled)`, `reconcile($("tabrow"), visibleTabs(state.chat.enabled)`, `visibleTabs(state.chat.enabled)`, `waitingCount(state.sessions.panes)`)
	containsAll(t, files["lib.js"], `TABS = Object.freeze(["queue", "sessions", "grants", "activity", "settings", "chat"])`)
	for _, gone := range []string{`text: " soon"`, "arrive in a later release"} {
		if strings.Contains(app, gone) {
			t.Fatalf("app.js still advertises a Sessions tab that is not there: %q", gone)
		}
	}
}

func TestFrontendSendsTheFingerprintWithEveryDecision(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	for _, endpoint := range []string{"/api/approve", "/api/deny", "/api/always"} {
		line := lineContaining(t, app, `"`+endpoint+`"`)
		if !strings.Contains(line, "fingerprint: req.fingerprint") {
			t.Fatalf("%s call lacks the fingerprint: %s", endpoint, line)
		}
	}
	for _, endpoint := range []string{"/api/grant/preview", "/api/grant/create"} {
		idx := strings.Index(app, `"`+endpoint+`"`)
		if idx < 0 {
			t.Fatalf("no call to %s", endpoint)
		}
		window := app[idx : idx+400]
		if !strings.Contains(window, "fingerprint: editor.fingerprint") && !strings.Contains(window, "requestGrantBody(editor)") {
			t.Fatalf("%s call lacks the fingerprint: %s", endpoint, window)
		}
	}
	containsAll(t, app, "fingerprint: editor.fingerprint", "tapsBlocked()", "SETTLE_MS")
	containsAll(t, app, `api("/api/deny-batch", { items })`, "batchItems(state.snap.pending, state.select.ids)")
	lib := staticFiles(t, ".js")["lib.js"]
	containsAll(t, lib, "fingerprint: p.fingerprint")
	for name, src := range staticFiles(t, ".js") {
		if regexp.MustCompile(`(?i)approve-batch|approveBatch|approve-all|approveAll`).MatchString(src) {
			t.Fatalf("%s offers a batch approve", name)
		}
	}
	views := staticFiles(t, ".js")["views.js"]
	containsAll(t, views, "disabled: ctx.frozen")
}

func lineContaining(t *testing.T, src, needle string) string {
	t.Helper()
	for _, line := range strings.Split(src, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("no line contains %s", needle)
	return ""
}

func TestFrontendUsesTheSharedQueueChangeRule(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	containsAll(t, app, "applyQueue(state.snap.pending, live)", "pruneExpired(", "queueChange(")
	if strings.Contains(app, "state.selected = Math.max(0") {
		t.Fatal("selection is clamped by index again")
	}
}

func TestServiceWorkerCanOnlyReadStateAndDenyNeverApprove(t *testing.T) {
	files := staticFiles(t, ".js")
	endpoint := regexp.MustCompile(`/api/[A-Za-z0-9/_-]+`)
	for _, name := range []string{"sw.js", "swcore.js"} {
		src := files[name]
		if strings.Contains(src, "/api/approve") || regexp.MustCompile(`(?i)approve`).MatchString(src) {
			t.Fatalf("%s mentions approving", name)
		}
		for _, m := range endpoint.FindAllString(src, -1) {
			if m != "/api/state" && m != "/api/deny" && m != "/api/asks/deny" {
				t.Fatalf("%s uses %s", name, m)
			}
		}
		if regexp.MustCompile(`importScripts|XMLHttpRequest|WebSocket|sendBeacon|https?://`).MatchString(src) {
			t.Fatalf("%s reaches for a network primitive it does not need", name)
		}
	}
	containsAll(t, files["app.js"], `register("/sw.js", { type: "module" })`)
	containsAll(t, files["sw.js"], `import {`, `"/swcore.js"`, `addEventListener("push"`, `addEventListener("notificationclick"`)
}

func TestPushPageCodeUsesOnlyThePushEndpointsAndAGestureDrivenPermissionRequest(t *testing.T) {
	push := staticFiles(t, ".js")["push.js"]
	endpoint := regexp.MustCompile(`"(/api/[A-Za-z0-9/_-]+)"`)
	allowed := map[string]bool{"/api/push/status": true, "/api/push/subscribe": true, "/api/push/unsubscribe": true, "/api/push/test": true}
	for _, m := range endpoint.FindAllStringSubmatch(push, -1) {
		if !allowed[m[1]] {
			t.Fatalf("push.js calls %s", m[1])
		}
	}
	if strings.Count(push, "Notification.requestPermission()") != 1 {
		t.Fatal("exactly one permission request, inside enablePush")
	}
	body := push[strings.Index(push, "export async function enablePush"):]
	body = body[:strings.Index(body, "export async function disablePush")]
	first := strings.Index(body, "await ")
	if first < 0 || !strings.HasPrefix(body[first:], "await Notification.requestPermission()") {
		t.Fatal("the permission request must be the first await so the click's user gesture is still live")
	}
}

func TestPushCodeBoundsTheServiceWorkerWait(t *testing.T) {
	push := staticFiles(t, ".js")["push.js"]
	if strings.Count(push, "navigator.serviceWorker.ready") != 1 {
		t.Fatal("push.js awaits navigator.serviceWorker.ready outside workerReady")
	}
	containsAll(t, push, "withTimeout(navigator.serviceWorker.ready, SW_READY_MS)", "swFailed")
}

var vendorRow = regexp.MustCompile("(?m)^\\| `([^`]+)` \\| `[^`]+` \\| `([0-9a-f]{64})` \\| `([0-9a-f]{64})` \\| ([^|]+) \\|$")

func vendorFiles(t *testing.T) map[string][]byte {
	t.Helper()
	entries, err := embeddedStatic.ReadDir("static/vendor")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		raw, err := embeddedStatic.ReadFile("static/vendor/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = raw
	}
	return out
}

func TestVendoredTerminalFilesAreTheTarballFilesMinusTheSourceMapComment(t *testing.T) {
	files := vendorFiles(t)
	type row struct{ original, shipped, removed string }
	recorded := map[string]row{}
	for _, m := range vendorRow.FindAllStringSubmatch(string(files["VENDOR.md"]), -1) {
		recorded[m[1]] = row{m[2], m[3], strings.TrimSpace(m[4])}
	}
	for name, raw := range files {
		if name == "VENDOR.md" {
			continue
		}
		want, ok := recorded[name]
		if !ok {
			t.Errorf("%s is not recorded in VENDOR.md", name)
			continue
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != want.shipped {
			t.Errorf("%s: shipped sha256 %x is not the one VENDOR.md records (%s)", name, sum, want.shipped)
		}
		original := raw
		if want.removed != "none" {
			if !strings.HasSuffix(name, ".mjs") || want.removed != "`//# sourceMappingURL="+name+".map` (last line)" {
				t.Errorf("%s: unexpected modification %q", name, want.removed)
			}
			original = append(append([]byte(nil), raw...), []byte("//# sourceMappingURL="+name+".map\n")...)
		}
		osum := sha256.Sum256(original)
		if hex.EncodeToString(osum[:]) != want.original {
			t.Errorf("%s: with the removed line restored the file hashes to %x, not the tarball's %s", name, osum, want.original)
		}
		if strings.Contains(string(raw), "sourceMappingURL") {
			t.Errorf("%s still names a source map", name)
		}
	}
	if len(recorded) != len(files)-1 {
		t.Errorf("VENDOR.md records %d files, the directory holds %d", len(recorded), len(files)-1)
	}
	containsAll(t, string(files["VENDOR.md"]), "908e66e04af6c8dc6b00dd3b54de088e2e81e5ed866284fd6c2fb3c2d1c7a3f6", "26003b4517a132b64e4ff228fd88a5fda3fff5e606c76093f6dcff772e9ecec0", "b51c9ca08dfd1b35e1f1b833334497a9a8412110569b26e03cb6e1ab7341fb61", "6.0.0", "0.11.0", "0.19.0")
}

func TestOnlyXtermAndTheFitAndWebglAddonsAreVendoredWithTheirLicenses(t *testing.T) {
	files := vendorFiles(t)
	want := []string{"LICENSE-addon-fit", "LICENSE-addon-webgl", "LICENSE-xterm", "VENDOR.md", "addon-fit.mjs", "addon-webgl.mjs", "xterm.css", "xterm.mjs"}
	var got []string
	for name := range files {
		got = append(got, name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("vendor directory holds %v, want %v", got, want)
	}
	for _, name := range []string{"LICENSE-xterm", "LICENSE-addon-fit", "LICENSE-addon-webgl"} {
		containsAll(t, string(files[name]), "Permission is hereby granted, free of charge")
	}
	for _, name := range []string{"xterm.mjs", "addon-webgl.mjs"} {
		for _, forbidden := range []string{"navigator.clipboard", "writeText(", "WebLinksAddon", "ClipboardAddon", "XMLHttpRequest", "WebSocket", "eval(", "new Function", "fetch(", "sendBeacon"} {
			if strings.Contains(string(files[name]), forbidden) {
				t.Errorf("%s contains %q", name, forbidden)
			}
		}
	}
	if css := string(files["xterm.css"]); strings.Contains(css, "url(") || strings.Contains(css, "@import") {
		t.Error("xterm.css fetches a resource")
	}
}

func TestOnlyTheTerminalModuleImportsVendoredCode(t *testing.T) {
	importRE := regexp.MustCompile(`from\s+"([^"]+)"|import\(\s*"([^"]+)"`)
	for name, src := range staticFiles(t, ".js") {
		for _, m := range importRE.FindAllStringSubmatch(src, -1) {
			spec := m[1] + m[2]
			vendored := strings.Contains(spec, "vendor/")
			if vendored && name != "terminal.js" {
				t.Errorf("%s imports %s; only terminal.js may load vendored code", name, spec)
			}
			if vendored && spec != "./vendor/xterm.mjs" && spec != "./vendor/addon-fit.mjs" && spec != "./vendor/addon-webgl.mjs" {
				t.Errorf("%s imports %s", name, spec)
			}
		}
	}
	index := staticFiles(t, ".html")["index.html"]
	if strings.Count(index, "/vendor/") != 1 || !strings.Contains(index, `href="/vendor/xterm.css"`) {
		t.Fatal("index.html may link only the xterm stylesheet from vendor")
	}
	if strings.Contains(staticFiles(t, ".js")["app.js"], `from "./terminal.js"`) {
		t.Fatal("app.js must load terminal.js lazily so xterm is not fetched on every page load")
	}
}

func TestTerminalFrontendLoadsOnlyTheFitAndWebglAddonsAndArmsNoLinkOrClipboardPath(t *testing.T) {
	files := staticFiles(t, ".js")
	for _, name := range []string{"terminal.js", "termlib.js"} {
		src := files[name]
		for _, banned := range []string{"WebLinksAddon", "ClipboardAddon", "navigator.clipboard", "window.open", "location.href", "location.assign", "document.execCommand", "allowProposedApi: true", "allowNonHttpProtocols: true", "registerLinkProvider", "innerText"} {
			if strings.Contains(src, banned) {
				t.Errorf("%s contains %q", name, banned)
			}
		}
	}
	terminal := files["terminal.js"]
	if strings.Count(terminal, "loadAddon(") != 2 || !strings.Contains(terminal, "term.loadAddon(fit)") || !strings.Contains(terminal, "term.loadAddon(webgl)") {
		t.Fatal("terminal.js loads an addon besides the fit and webgl addons")
	}
	containsAll(t, terminal, "new WebglAddon()", "webgl.onContextLoss(() => webgl.dispose())")
	containsAll(t, files["termlib.js"], "allowProposedApi: false", "allowNonHttpProtocols: false", "SWALLOWED_OSC = Object.freeze([4, 8, 10, 11, 12, 52])", "linkHandler:", "disableStdin: mode !== \"input\"")
	containsAll(t, terminal, "hardenTerminal(term)", "installStyleNonce(document, styleNonce(document))", `mode !== "input" || !gate.allowed()`, `!isOpen() || !gate.allowed()`, "createInputGate()")
}

func TestEveryXtermInstanceIsBuiltHardenedAndTheHistoryOneIsReadOnly(t *testing.T) {
	files := staticFiles(t, ".js")
	terminal := files["terminal.js"]
	if strings.Count(terminal, "new Terminal(") != 1 {
		t.Fatal("xterm instances must come from newTerminal, which hardens them")
	}
	newTerminal := terminal[strings.Index(terminal, "function newTerminal("):]
	newTerminal = newTerminal[:strings.Index(newTerminal, "\n}\n")]
	containsAll(t, newTerminal, "new Terminal(options)", "hardenTerminal(term)")
	containsAll(t, files["historylib.js"], "...terminalOptions(\"view\")", "disableStdin: true")
	containsAll(t, files["termhistory.js"], "newTerminal(historyOptions(fontSize))", "useWebgl(term)", "term.write(state.text")
	for _, banned := range []string{"onData", "onBinary", "socket", "WebSocket", "innerHTML", "term.focus("} {
		if strings.Contains(files["termhistory.js"], banned) {
			t.Errorf("termhistory.js contains %q", banned)
		}
	}
}

func TestTerminalHeaderActionsAreIconsOnAPhoneWithNamesAndTheMachinePrefixGoes(t *testing.T) {
	files := staticFiles(t, ".js", ".css", ".svg")
	terminal := files["terminal.js"]
	containsAll(t, terminal, `class: "btn slim iconic"`, `"aria-label": action.label`, `title: action.text`, `h("span", { class: "btn-txt", text: action.text })`,
		"headerButton(HEADER_ACTIONS.history", "headerButton(HEADER_ACTIONS.smaller", "headerButton(HEADER_ACTIONS.larger", `class: "term-machine"`)
	if strings.Contains(terminal, `class: "btn slim", type: "button", "aria-label": "Smaller text"`) {
		t.Fatal("the A- button went back to a text-only button")
	}
	css := files["style.css"]
	phone := css[strings.Index(css, ".btn.iconic .icon { display: none; }"):]
	phone = phone[:strings.Index(phone, "\n}\n")]
	containsAll(t, phone, "@media (max-width: 600px)", ".term-head .btn.iconic { width: 40px;", ".btn.iconic .icon { display: block; }", ".btn.iconic .btn-txt { display: none; }", ".term-machine { display: none; }")
	if strings.Contains(strings.SplitN(phone, "@media", 2)[0], "btn-txt") {
		t.Fatal("desktop must keep the text labels")
	}
	for _, id := range []string{"history", "text-smaller", "text-larger"} {
		if !strings.Contains(files["icons.svg"], `<symbol id="`+id+`"`) {
			t.Errorf("icons.svg has no %s symbol", id)
		}
	}
}

func TestTerminalOutputReachesOnlyXtermAsBytes(t *testing.T) {
	terminal := staticFiles(t, ".js")["terminal.js"]
	uses := regexp.MustCompile(`event\.data`).FindAllStringIndex(terminal, -1)
	if len(uses) != 3 {
		t.Fatalf("event.data is used %d times, want the type check, the strict wheel notice parse and the byte write", len(uses))
	}
	containsAll(t, terminal, `typeof event.data === "string"`, "parseWheelNotice(event.data)", "if (ok !== null) setWheel(ok)", "term.write(new Uint8Array(event.data))", "closedText.textContent = closeText(event.reason, deps.mux())")
	if regexp.MustCompile(`textContent\s*=\s*[^;]*event\.(data|reason)`).FindString(strings.ReplaceAll(terminal, "closeText(event.reason, deps.mux())", "")) != "" {
		t.Fatal("a server string reaches the DOM without a fixed mapping")
	}
}

func TestKeyboardShortcutsAndLockCannotLeaveATerminalBehind(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	onKey := strings.SplitN(app[strings.Index(app, "function onKey(e)"):], "\n", 4)
	head := onKey[1] + "\n" + onKey[2]
	if !strings.Contains(head, "sheet.isOpen") || !strings.Contains(head, "state.terminal") || !strings.Contains(head, "return;") {
		t.Fatalf("onKey does not stand down for an open sheet or a terminal: %s", head)
	}
	lock := app[strings.Index(app, "function showLock("):]
	lock = lock[:strings.Index(lock, "\n}\n")]
	containsAll(t, lock, "state.terminal.destroy()")
	terminal := staticFiles(t, ".js")["terminal.js"]
	containsAll(t, terminal, "appRoot.inert = true", "appRoot.inert = false")
}

func TestModeButtonsFollowTheBrokerNotTheStreamAndLockClearsPrefetch(t *testing.T) {
	files := staticFiles(t, ".js")
	app := files["app.js"]
	screens := files["screens.js"]
	mode := screens[strings.Index(screens, "function segButton"):]
	if strings.Contains(mode, "ctx.frozen") || !strings.Contains(mode, "disabled: offline") || strings.Count(mode, "offline,") < 2 || !strings.Contains(mode, "const offline = ctx.brokerOffline") {
		t.Fatalf("mode controls must be gated on ctx.brokerOffline only: %s", mode)
	}
	containsAll(t, app, "brokerOffline: !snap.connected", "JSON.stringify([snap.mode, snap.notice, snap.connected, state.push")
	lock := app[strings.Index(app, "function showLock("):]
	lock = lock[:strings.Index(lock, "\n}\n")]
	containsAll(t, lock, "clearPrefetch()")
	containsAll(t, files["terminal.js"], "if (destroyed) return;")
}

func TestFrontendTerminalCallsUseOnlyTheTerminalEndpoints(t *testing.T) {
	files := staticFiles(t, ".js")
	allowed := map[string]bool{"/api/sessions": true, "/api/sessions/new": true, "/api/sessions/prompt": true, "/api/terminal/ticket": true, "/api/input/begin": true, "/api/input/finish": true}
	endpoint := regexp.MustCompile(`"(/api/(?:sessions|terminal|input)[A-Za-z0-9/_-]*)"`)
	for name, src := range files {
		for _, m := range endpoint.FindAllStringSubmatch(src, -1) {
			if !allowed[m[1]] {
				t.Errorf("%s calls %s", name, m[1])
			}
		}
	}
	passkey := files["passkey.js"]
	for _, call := range []string{`api("/api/terminal/ticket", { machine, pane, mode, replace })`, `api("/api/input/begin", {})`, `api("/api/input/finish", { ...assertionBody(cred), via })`} {
		if !strings.Contains(passkey, call) {
			t.Errorf("passkey.js lacks %s", call)
		}
	}
	if strings.Contains(files["terminal.js"], "/api/") {
		t.Error("terminal.js talks to the API itself; step-ups belong to passkey.js")
	}
	ticket := passkey[strings.Index(passkey, "export function terminalTicket"):]
	if strings.Contains(ticket[:strings.Index(ticket, "\n}\n")], "withGesture") {
		t.Error("a terminal ticket must never prompt for a passkey")
	}
	app := files["app.js"]
	if strings.Count(app, "inputStepUp()") != 1 || !strings.Contains(app, "if (!state.inputGranted) {\n    await inputStepUp();") {
		t.Error("the input passkey step-up must have one call site, guarded by state.inputGranted")
	}
	if strings.Count(app, "await ensureInputGrant();") != 4 {
		t.Error("the terminal input toggle, the new-session Create, an alert send and an ask note must all go through ensureInputGrant")
	}
	containsAll(t, passkey, "navigator.credentials.get")
	if strings.Count(passkey, "navigator.credentials.get") != 1 {
		t.Error("the passkey prompt must be requested only through withGesture")
	}
	if strings.Count(passkey, "retryRefusals: true") != 1 || !strings.Contains(passkey, `withGesture(inputOptions, INPUT_KEY, "input", { retryRefusals: true })`) {
		t.Error("only the input step-up offers Try again after a refusal")
	}
}

func TestNewSessionCreateRunsTheStepUpInsideTheTapBeforeAnyOtherAwait(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	body := app[strings.Index(app, "async function submitNewSession"):]
	body = body[:strings.Index(body, "\n}\n")]
	first := strings.Index(body, "await ")
	if first < 0 || !strings.HasPrefix(body[first:], "await ensureInputGrant();") {
		t.Fatalf("the first await in submitNewSession must be ensureInputGrant, so navigator.credentials.get runs inside the tap: %s", body)
	}
	if strings.Contains(body[:first], "api(") {
		t.Fatal("submitNewSession reaches the network before the passkey prompt")
	}
}

func TestEveryIconTheScriptsUseIsASymbolInTheSameOriginSprite(t *testing.T) {
	files := staticFiles(t, ".js", ".svg", ".html")
	sprite := files["icons.svg"]
	if regexp.MustCompile(`(?i)<script|href="https?:|xlink:href="[^#]`).MatchString(sprite) {
		t.Fatal("the sprite carries script or an external reference")
	}
	used := map[string]bool{}
	for name, src := range files {
		if !strings.HasSuffix(name, ".js") {
			continue
		}
		for _, m := range regexp.MustCompile(`icon\("([a-z-]+)"`).FindAllStringSubmatch(src, -1) {
			used[m[1]] = true
		}
	}
	lib := files["lib.js"]
	for _, m := range regexp.MustCompile(`(?:icon: |: )"([a-z-]+)"`).FindAllStringSubmatch(lib[strings.Index(lib, "TAB_ICONS"):strings.Index(lib, "KEY_HINTS")], -1) {
		used[m[1]] = true
	}
	for _, src := range []string{lib, files["termlib.js"]} {
		for _, m := range regexp.MustCompile(`icon: "([a-z-]+)"`).FindAllStringSubmatch(src, -1) {
			used[m[1]] = true
		}
	}
	if len(used) < 8 {
		t.Fatalf("found only %v", used)
	}
	for id := range used {
		if !strings.Contains(sprite, `<symbol id="`+id+`"`) {
			t.Errorf("icon %q has no symbol in icons.svg", id)
		}
	}
	if !strings.Contains(files["dom.js"], `/icons.svg#`) {
		t.Fatal("icons must come from /icons.svg")
	}
}

func TestPagesDoNotDrawUnderTheStatusBar(t *testing.T) {
	for name, page := range staticFiles(t, ".html") {
		if strings.Contains(page, "apple-mobile-web-app-status-bar-style") || strings.Contains(page, "black-translucent") {
			t.Fatalf("%s sets a translucent status bar, which iOS 26 blurs the header under", name)
		}
	}
}

func TestShellHasTheHeaderControlsAndTheBottomNav(t *testing.T) {
	index := staticFiles(t, ".html")["index.html"]
	containsAll(t, index, `id="mode"`, `id="bell"`, `id="live"`, `id="nav"`, `id="tabrow"`, `id="hints"`, `id="sheet"`, `viewport-fit=cover`, `<meta name="theme-color" content="#21252b">`)
	if strings.Contains(index, `id="lock"`) {
		t.Fatal("Lock moved to Settings")
	}
	sw := staticFiles(t, ".js")["sw.js"]
	containsAll(t, sw, `"/icons.svg"`, `"/sheet.js"`)
}

func TestEveryNameTheScriptsCallResolves(t *testing.T) {
	call := regexp.MustCompile(`(?:^|[^.\w$])([A-Za-z_$][\w$]*)\s*\(`)
	declared := regexp.MustCompile(`(?:function\*?\s+|\b(?:const|let|var|class)\s+)([A-Za-z_$][\w$]*)`)
	imported := regexp.MustCompile(`(?s)\bimport\s*\{([^}]*)\}\s*from|\bimport\s+([A-Za-z_$][\w$]*)\s+from`)
	params := regexp.MustCompile(`(?:function\*?\s*[\w$]*\s*)?\(([^()]*)\)\s*(?:=>|\{)`)
	destructured := regexp.MustCompile(`\b(?:const|let|var)\s*\{([^}]*)\}`)
	arrowOne := regexp.MustCompile(`([A-Za-z_$][\w$]*)\s*=>`)
	word := regexp.MustCompile(`[A-Za-z_$][\w$]*`)
	quoted := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	method := regexp.MustCompile(`^\s*(?:async\s+|get\s+|set\s+|static\s+)?[A-Za-z_$][\w$]*\s*\([^)]*\)\s*\{`)
	builtin := map[string]bool{}
	for _, name := range strings.Fields(`if for while switch catch function return typeof await async new import super
		Boolean String Number Array Object Set Map WeakMap Date JSON Math Error Promise Symbol Uint8Array URL URLSearchParams TextEncoder Event EventTarget AbortController
		setTimeout clearTimeout setInterval clearInterval fetch atob btoa structuredClone encodeURIComponent decodeURIComponent parseInt parseFloat isFinite
		WebSocket EventSource ResizeObserver Terminal FitAddon WebglAddon Notification matchMedia getComputedStyle requestAnimationFrame cancelAnimationFrame
		register addEventListener resolve reject not activate hover leave clock`) {
		builtin[name] = true
	}
	for name, src := range staticFiles(t, ".js") {
		known := map[string]bool{}
		for _, m := range declared.FindAllStringSubmatch(src, -1) {
			known[m[1]] = true
		}
		for _, m := range imported.FindAllStringSubmatch(src, -1) {
			for _, w := range word.FindAllString(m[1]+" "+m[2], -1) {
				known[w] = true
			}
		}
		for _, m := range params.FindAllStringSubmatch(src, -1) {
			for _, w := range word.FindAllString(m[1], -1) {
				known[w] = true
			}
		}
		for _, m := range destructured.FindAllStringSubmatch(src, -1) {
			for _, w := range word.FindAllString(m[1], -1) {
				known[w] = true
			}
		}
		for _, m := range arrowOne.FindAllStringSubmatch(src, -1) {
			known[m[1]] = true
		}
		for i, line := range strings.Split(src, "\n") {
			if method.MatchString(line) {
				continue
			}
			for _, m := range call.FindAllStringSubmatch(quoted.ReplaceAllString(line, `""`), -1) {
				if !known[m[1]] && !builtin[m[1]] {
					t.Errorf("%s:%d calls %s, which is not defined, imported or a parameter", name, i+1, m[1])
				}
			}
		}
	}
}

func TestCardsAreRebuiltWhenTheirSessionNameChangesButTheFingerprintDoesNot(t *testing.T) {
	files := staticFiles(t, ".js")
	containsAll(t, files["views.js"], `item.req.session ? item.req.session.name : ""`)
	if strings.Contains(files["lib.js"], "fingerprint: p.session") {
		t.Fatal("the session name must stay out of what a decision carries")
	}
}

func TestServiceWorkerPrecachesEveryModuleTheAppImportsStatically(t *testing.T) {
	files := staticFiles(t, ".js")
	sw := files["sw.js"]
	list := sw[strings.Index(sw, "ASSETS"):strings.Index(sw, "];")]
	imports := regexp.MustCompile(`(?m)^import[^;]*?\bfrom\s+"\./([a-z]+\.js)";`)
	for name, src := range files {
		if name == "sw.js" || name == "swcore.js" || name == "enroll.js" {
			continue
		}
		for _, m := range imports.FindAllStringSubmatch(src, -1) {
			if !strings.Contains(list, `"/`+m[1]+`"`) {
				t.Errorf("%s imports %s, which the service worker does not precache", name, m[1])
			}
		}
	}
	if strings.Contains(list, `"/terminal.js"`) {
		t.Error("terminal.js is loaded on demand with xterm and is not precached")
	}
}

func TestGrantCreateWaitsForItsPreviewAndBypassOffersNoInfinity(t *testing.T) {
	files := staticFiles(t, ".js")
	containsAll(t, files["app.js"], `submitStep(editor) === "preview"`, "bypassDurationError(duration)", `req.session.status === "verified"`)
	containsAll(t, files["grantform.js"], "createReady(next)")
	containsAll(t, files["screens.js"], "chips: BYPASS_CHIPS")
	if strings.Contains(files["app.js"], "grantDeps.revoke(g)") && !strings.Contains(files["app.js"], "grantDeps.revoke(g, () => showSessionDetail(p))") {
		t.Fatal("a revoke from the session detail skips its confirm")
	}
}

func TestOnlyThrottledPingsKeepASessionAliveFromTheClient(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	touch := app[strings.Index(app, "function touch()"):]
	touch = touch[:strings.Index(touch, "\n}\n")]
	containsAll(t, touch, "now - lastPing < PING_EVERY_MS", `api("/api/ping", {})`)
	containsAll(t, app, `document.addEventListener("pointerdown", touch)`, `document.addEventListener("keydown", touch)`)
}

func TestServiceWorkerIsNetworkFirstSoADeployIsNeverServedStaleFromItsCache(t *testing.T) {
	sw := staticFiles(t, ".js")["sw.js"]
	handler := sw[strings.Index(sw, `addEventListener("fetch"`):]
	handler = handler[:strings.Index(handler, "\n});")]
	network, fallback := strings.Index(handler, "fetch(req)"), strings.Index(handler, "caches.match(req)")
	if network < 0 || fallback < network || strings.Index(handler, ".catch(") > fallback || strings.Count(handler, "caches.match") != 1 {
		t.Fatalf("the cache may only answer after the network failed: %s", handler)
	}
	containsAll(t, sw, `"/",`, `"/build.js"`)
}

func funcBody(t *testing.T, src, signature string) string {
	t.Helper()
	at := strings.Index(src, signature)
	if at < 0 {
		t.Fatalf("no %s", signature)
	}
	body := src[at:]
	end := strings.Index(body, "\n}\n")
	if end < 0 {
		t.Fatalf("%s is not closed", signature)
	}
	return body[:end]
}

func TestApprovalDockHasNoKeyHandlers(t *testing.T) {
	files := staticFiles(t, ".js")
	app := files["app.js"]
	dock := funcBody(t, app, "function renderDock()") + funcBody(t, app, "function dockCtx(") + funcBody(t, app, "function watchDock(") + funcBody(t, app, "function returnFocus(") + files["docklib.js"]
	for _, banned := range []string{"keydown", "keyup", "keypress", "e.key", "KeyboardEvent", "keyAction"} {
		if strings.Contains(dock, banned) {
			t.Errorf("dock code mentions %q; a and d must not be bound to the dock", banned)
		}
	}
}

func TestCollapsedDockOffersNoDecisionAndExpandsOnTap(t *testing.T) {
	files := staticFiles(t, ".js", ".css")
	bar := funcBody(t, files["views.js"], "export function dockBar(")
	for _, banned := range []string{"decisionRow", "approve", "deny", "Approve", "Deny"} {
		if strings.Contains(bar, banned) {
			t.Errorf("the collapsed dock bar mentions %q; a decision needs the expanded card", banned)
		}
	}
	containsAll(t, bar, `"aria-expanded": "false"`, "ctx.expand()")
	containsAll(t, files["views.js"], "dock-collapse", `"aria-expanded": "true"`)
	containsAll(t, files["app.js"], `":o"`, "dockBar(view.req")
	if !strings.Contains(files["style.css"], ".dock-bar {") {
		t.Error("style.css has no .dock-bar rule")
	}
}

func TestTerminalHeaderAttachMirrorsTheKeybarAttach(t *testing.T) {
	files := staticFiles(t, ".js", ".css")
	terminal := files["terminal.js"]
	containsAll(t, terminal, `class: "btn slim iconic head-attach"`, "onclick: () => picker.click()", "headAttach.hidden = !showKeys")
	css := files["style.css"]
	containsAll(t, css, "@media (pointer: coarse), (max-width: 640px) {\n  .term-head .head-attach { display: none; }")
	if !strings.Contains(css, "@media (pointer: coarse), (max-width: 640px) {\n  .keybar:not([hidden]) { display: flex; }") {
		t.Error("the header Attach must hide under exactly the media query that shows the key bar")
	}
}

func TestApprovalDockDecidesThroughTheSharedActions(t *testing.T) {
	app := staticFiles(t, ".js")["app.js"]
	if n := strings.Count(app, `"/api/approve"`); n != 1 {
		t.Fatalf("/api/approve is called from %d places; the dock must go through actions.approve", n)
	}
	if n := strings.Count(app, `"/api/deny"`); n != 1 {
		t.Fatalf("/api/deny is called from %d places; the dock must go through actions.deny", n)
	}
}

func TestLiveTerminalScrollsThroughWheelFramesOnTheHostAndNeverThroughRawBytes(t *testing.T) {
	files := staticFiles(t, ".js", ".css")
	terminal := files["terminal.js"]
	containsAll(t, terminal, `"wheel",`, "{ capture: true, passive: false }", "e.stopPropagation()", "e.preventDefault()", `"touchmove"`, "{ passive: false }", "stepCell(cellHeight())", "latestSteps(tracker.above())", "parseWheelNotice(event.data)", "wheelFrame(dir, n)", "ticket.wheel === true", "WHEEL_HINT")
	if strings.Contains(terminal, `\x1b[<6`) || strings.Contains(files["wheellib.js"], `\x1b[<6`) {
		t.Error("the client must never build the wheel escape sequences; the relay does")
	}
	if !strings.Contains(files["style.css"], ".term-host { flex: 1; min-height: 0; padding: 4px 8px; overflow: hidden; background: var(--bg); touch-action: none;") {
		t.Error("the terminal host must own its touches with touch-action: none")
	}
	if !strings.Contains(files["sw.js"], `"/wheellib.js"`) {
		t.Error("wheellib.js is missing from the service worker's asset list")
	}
}

func TestClientAndRelayAgreeOnTheWheelFrameShape(t *testing.T) {
	lib := staticFiles(t, ".js")["wheellib.js"]
	interval := regexp.MustCompile(`export const WHEEL_MIN_INTERVAL_MS = (\d+);`).FindStringSubmatch(lib)
	if interval == nil {
		t.Fatal("wheellib.js has no WHEEL_MIN_INTERVAL_MS")
	}
	ms, _ := strconv.Atoi(interval[1])
	if ms < 1 || 1000/ms > termWheelRate {
		t.Errorf("the client may send %d wheel frames a second but the relay drops past %d", 1000/max(ms, 1), termWheelRate)
	}
	containsAll(t, lib, "export const WHEEL_MAX = "+strconv.Itoa(termWheelMax)+";", `{ t: "wheel", dir, n }`, `dir !== "up" && dir !== "down"`)
}

func TestAlertTextIsPlainTextAndItsOnlyActionsAreDismissAndTheTwoSessionSheets(t *testing.T) {
	files := staticFiles(t, ".js")
	screen := files["alertsscreen.js"]
	containsAll(t, screen, `h("div", { class: "alert-text", text: a.text })`, `text: "Dismiss"`, `text: "New session"`, `text: "Send to session"`, "ctx.newSession(a)", "ctx.send(a)")
	if got := strings.Count(screen, "a.text"); got != 1 {
		t.Fatalf("alert text is used %d times in the screen, want only the plain-text node", got)
	}
	if got := regexp.MustCompile(`href:\s*[^,}]+`).FindAllString(screen, -1); len(got) != 1 || got[0] != "href: d.url" {
		t.Fatalf("the only link in the alerts screen is the device code's: %v", got)
	}
	alertCard := screen[strings.Index(screen, "function alertCard"):strings.Index(screen, "export function alertsView")]
	if got := strings.Count(alertCard, `h("button"`); got != 3 {
		t.Fatalf("an alert card has %d buttons, want Dismiss, New session and Send to session", got)
	}
	for _, word := range []string{"Approve", "Deny", "Grant", "approve", "deny", "/api/queue", "/api/grant", "/api/"} {
		if strings.Contains(screen, word) {
			t.Errorf("the alerts screen mentions %q", word)
		}
	}
	containsAll(t, files["app.js"], `"/api/alerts/dismiss", { id: a.id }`)
}

func TestAnAlertIsOnlyEverSentFromTheConfirmingSheet(t *testing.T) {
	files := staticFiles(t, ".js")
	app := files["app.js"]
	if got := strings.Count(app, `"/api/sessions/prompt"`); got != 1 {
		t.Fatalf("app.js calls the prompt endpoint %d times, want once", got)
	}
	submit := app[strings.Index(app, "async function submitSend"):strings.Index(app, "async function confirmSent")]
	containsAll(t, submit, `"/api/sessions/prompt", check.body`, "Date.now() < st.armedAt", "validateSend(st.form)", "await ensureInputGrant();")
	if strings.Contains(files["alertsscreen.js"], "/api/") || strings.Contains(files["alertsend.js"], "api(") {
		t.Fatal("the alert card or its helpers talk to the API; only the confirming sheet may")
	}
	containsAll(t, files["alertsend.js"], "export const DECISION_GUARD_MS = 500;")
	containsAll(t, files["sheet.js"], "guardMs")
	containsAll(t, app, "guardMs: DECISION_GUARD_MS")
}
