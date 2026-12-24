package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

//go:embed static
var embeddedStatic embed.FS

const (
	cspTemplate           = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'%s; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
	maxBodyBytes          = 64 << 10
	ceremonyTTL           = 2 * time.Minute
	failureLimit          = 5
	failureWindow         = 10 * time.Minute
	noteLimit             = 200
	durationLimit         = 32
	requestHeader         = "X-Broker-Web"
	styleNoncePlaceholder = "__STYLE_NONCE__"
	buildPlaceholder      = "__BUILD__"
	buildHeader           = "X-Broker-Web-Build"
	buildIDLength         = 12
	errCeremonyGone       = "ceremony expired or unknown"
	clientErrorLimit      = 20
	clientErrorWindow     = time.Minute
	clientErrorMessage    = 200
	clientErrorName       = 64
)

func contentPolicy(origin string) string {
	socket := ""
	if u, err := url.Parse(origin); err == nil && u.Host != "" {
		socket = " wss://" + u.Host
	}
	return fmt.Sprintf(cspTemplate, socket)
}

func init() {
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	_ = mime.AddExtensionType(".js", "text/javascript; charset=utf-8")
	_ = mime.AddExtensionType(".mjs", "text/javascript; charset=utf-8")
}

type ceremony struct {
	kind  string
	data  webauthn.SessionData
	code  string
	label string
}

type ceremonies struct {
	mu    sync.Mutex
	clock func() time.Time
	book  ceremonyBook[ceremony]
}

func (c *ceremonies) put(node string, cer ceremony) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	c.book.put(node, cer.data.Challenge, cer, now, now.Add(ceremonyTTL))
}

func (c *ceremonies) take(node, kind, challenge string) (ceremony, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.book.take(node, challenge, c.clock(), func(cer ceremony) bool { return cer.kind == kind })
}

func staticBuildID(fsys fs.FS) (string, error) {
	sum := sha256.New()
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(sum, "%s\x00%d\x00", path, len(raw))
		sum.Write(raw)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil))[:buildIDLength], nil
}

type App struct {
	brand       branding
	build       string
	origin      string
	csp         string
	gate        *Gate
	sessions    *Sessions
	creds       *CredStore
	wa          *webauthn.WebAuthn
	codes       *EnrollCodes
	ceremonies  *ceremonies
	loginLimit  *limiter
	enrollLimit *limiter
	broker      *Broker
	pushStore   *PushStore
	notifier    *Notifier
	vapidPublic string
	testLimit   *limiter
	errorLimit  *limiter
	herdr       *Herdr
	approvalSrc []string
	panes       *Panes
	terms       *Terminals
	termAudit   *TerminalAudit
	termLimit   *limiter
	histLimit   *limiter
	newLimit    *limiter
	recent      *recentSessions
	showWait    time.Duration
	showEvery   time.Duration
	promptLimit *limiter
	askLimit    *limiter
	ask         AskConfig
	agents      []string
	termWatch   time.Duration
	termPing    time.Duration
	termPingGap time.Duration
	wheelEvery  time.Duration
	fg          *fgProbe
	advisor     *Advisor
	adviseLimit *limiter
	chat        *Chat
	upload      *Uploads
	listing     repeatListing
	devices     *DeviceStore
	devicePush  *DeviceNotifier
	deviceLog   *limiter
	started     time.Time
	tailLimit   *limiter
	showLimit   *limiter
	nonces      *nonceBook
	nodeAsks    *nodeRequests
	clock       func() time.Time
	log         *slog.Logger
	heartbeat   time.Duration
	done        chan struct{}
	closeOnce   sync.Once
}

type AppDeps struct {
	Name       string
	Origin     string
	RPID       string
	Gate       *Gate
	Creds      *CredStore
	Codes      *EnrollCodes
	Sessions   *Sessions
	Broker     *Broker
	Push       *PushStore
	Notifier   *Notifier
	VAPIDPub   string
	Herdr      *Herdr
	Approval   []string
	Agents     []string
	Ask        AskConfig
	Panes      *Panes
	Audit      *TerminalAudit
	Advisor    *Advisor
	Chat       *Chat
	Upload     *Uploads
	Devices    *DeviceStore
	DevicePush *DeviceNotifier
	Clock      func() time.Time
	Log        *slog.Logger
}

func newApp(d AppDeps) (*App, error) {
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  d.RPID,
		RPDisplayName:         "the-broker",
		RPOrigins:             []string{d.Origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationRequired,
		},
	})
	if err != nil {
		return nil, err
	}
	if d.Notifier != nil && d.DevicePush != nil {
		d.Notifier.native = d.DevicePush
	}
	if d.Panes != nil && d.Broker != nil {
		d.Panes.onRename = d.Broker.Poke
	}
	staticFS, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		return nil, err
	}
	build, err := staticBuildID(staticFS)
	if err != nil {
		return nil, err
	}
	brand := newBranding(d.Name)
	app := &App{
		brand:       brand,
		build:       brand.buildID(build),
		origin:      d.Origin,
		csp:         contentPolicy(d.Origin),
		gate:        d.Gate,
		sessions:    d.Sessions,
		creds:       d.Creds,
		wa:          wa,
		codes:       d.Codes,
		ceremonies:  &ceremonies{clock: d.Clock, book: newCeremonyBook[ceremony]()},
		loginLimit:  newLimiter(failureLimit, failureWindow, d.Clock),
		enrollLimit: newLimiter(failureLimit, failureWindow, d.Clock),
		broker:      d.Broker,
		pushStore:   d.Push,
		notifier:    d.Notifier,
		vapidPublic: d.VAPIDPub,
		testLimit:   newLimiter(1, testPushCooldown, d.Clock),
		errorLimit:  newLimiter(clientErrorLimit, clientErrorWindow, d.Clock),
		herdr:       d.Herdr,
		approvalSrc: slices.Clone(d.Approval),
		panes:       d.Panes,
		terms:       newTerminals(d.Clock),
		termAudit:   d.Audit,
		termLimit:   newLimiter(failureLimit, failureWindow, d.Clock),
		histLimit:   newLimiter(historyLimit, historySpan, d.Clock),
		newLimit:    newLimiter(newSessionLimit, newSessionSpan, d.Clock),
		promptLimit: newLimiter(promptSessionLimit, promptSessionSpan, d.Clock),
		askLimit:    newLimiter(askApproveLimit, askApproveSpan, d.Clock),
		ask:         d.Ask,
		agents:      agentsOrDefault(d.Agents),
		termWatch:   time.Second,
		termPing:    20 * time.Second,
		termPingGap: 10 * time.Second,
		wheelEvery:  wheelRecheck,
		fg:          newFgProbe(d.Herdr, wheelCacheTTL),
		advisor:     d.Advisor,
		adviseLimit: newLimiter(adviseLimitCount, adviseLimitSpan, d.Clock),
		chat:        d.Chat,
		upload:      d.Upload,
		devices:     d.Devices,
		devicePush:  d.DevicePush,
		deviceLog:   newLimiter(failureLimit, failureWindow, d.Clock),
		started:     d.Clock().Truncate(time.Millisecond),
		tailLimit:   newLimiter(tailReadLimit, tailReadSpan, d.Clock),
		showLimit:   newLimiter(showLimit, showSpan, d.Clock),
		nonces:      newNonceBook(d.Clock),
		nodeAsks:    newNodeRequests(d.Clock),
		recent:      newRecentSessions(d.Clock),
		showWait:    rexSelectWait,
		showEvery:   rexSelectEvery,
		clock:       d.Clock,
		log:         d.Log,
		heartbeat:   15 * time.Second,
		done:        make(chan struct{}),
	}
	if app.chat != nil {
		app.chat.onEnd = app.auditChatEnd
	}
	return app, nil
}

func (a *App) Close() {
	a.closeOnce.Do(func() {
		close(a.done)
		if a.chat != nil {
			a.chat.Close()
		}
	})
}

func (a *App) Handler() http.Handler {
	staticFS, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(staticFS)
	mux := http.NewServeMux()
	mux.Handle("GET /", files)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { a.serveIndex(w, r, staticFS) })
	mux.HandleFunc("GET /enroll", a.serveBranded(staticFS, "enroll.html", html.EscapeString))
	mux.HandleFunc("GET /enroll.html", a.serveBranded(staticFS, "enroll.html", html.EscapeString))
	mux.HandleFunc("GET /manifest.webmanifest", a.serveBranded(staticFS, "manifest.webmanifest", escapeJSON))
	mux.HandleFunc("GET /api/auth/status", a.handleStatus)
	mux.HandleFunc("POST /api/auth/client-error", a.handleClientError)
	mux.HandleFunc("POST /api/auth/login/begin", a.handleLoginBegin)
	mux.HandleFunc("POST /api/auth/login/finish", a.handleLoginFinish)
	mux.HandleFunc("POST /api/enroll/begin", a.handleEnrollBegin)
	mux.HandleFunc("POST /api/enroll/finish", a.handleEnrollFinish)
	mux.HandleFunc("POST /api/lock", a.authed(a.handleLock))
	mux.HandleFunc("POST /api/ping", a.authed(func(w http.ResponseWriter, r *http.Request, s Session) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("GET /api/state", a.authed(a.handleState))
	mux.HandleFunc("GET /api/events", a.authed(a.handleEvents))
	mux.HandleFunc("POST /api/approve", a.authed(a.decideHandler("approve")))
	mux.HandleFunc("POST /api/deny", a.authed(a.decideHandler("deny")))
	mux.HandleFunc("POST /api/always", a.authed(a.decideHandler("always")))
	mux.HandleFunc("POST /api/queue/approve", a.authed(a.queueHandler("approve")))
	mux.HandleFunc("POST /api/queue/deny", a.authed(a.queueHandler("deny")))
	mux.HandleFunc("POST /api/queue/deny-batch", a.authed(a.handleQueueDenyBatch))
	mux.HandleFunc("POST /api/asks/approve", a.authed(a.handleAskApprove))
	mux.HandleFunc("POST /api/asks/deny", a.authed(a.handleAskDeny))
	mux.HandleFunc("GET /api/alerts", a.authed(a.handleAlerts))
	mux.HandleFunc("POST /api/alerts/dismiss", a.authed(a.handleAlertDismiss))
	mux.HandleFunc("POST /api/gcp/login/code", a.authed(a.handleSignInCode))
	mux.HandleFunc("POST /api/deny-batch", a.authed(a.handleDenyBatch))
	mux.HandleFunc("POST /api/grant/preview", a.authed(a.handleGrantPreview))
	mux.HandleFunc("POST /api/grant/create", a.authed(a.handleGrantCreate))
	mux.HandleFunc("POST /api/grant/new/preview", a.authed(a.handleGrantNewPreview))
	mux.HandleFunc("POST /api/grant/new", a.authed(a.handleGrantNew))
	mux.HandleFunc("POST /api/grant/edit", a.authed(a.handleGrantEdit))
	mux.HandleFunc("POST /api/grant/extend", a.authed(a.handleGrantExtend))
	mux.HandleFunc("POST /api/grant/revoke", a.authed(a.handleGrantRevoke))
	mux.HandleFunc("POST /api/mode", a.authed(a.handleMode))
	mux.HandleFunc("GET /api/repeat-asks", a.authed(a.handleRepeatAsks))
	mux.HandleFunc("POST /api/repeat-asks/advise", a.authed(a.handleAdvise))
	mux.HandleFunc("GET /api/about", a.authed(a.handleAbout))
	mux.HandleFunc("GET /api/sessions", a.authed(a.handleSessions))
	mux.HandleFunc("GET /api/terminal/history", a.authed(a.handleTerminalHistory))
	mux.HandleFunc("POST /api/terminal/ticket", a.authed(a.handleTerminalTicket))
	mux.HandleFunc("POST /api/sessions/new", a.authed(a.handleNewSession))
	mux.HandleFunc("POST /api/sessions/prompt", a.authed(a.handlePromptSession))
	mux.HandleFunc("POST /api/input/begin", a.authed(a.handleInputBegin))
	mux.HandleFunc("POST /api/input/finish", a.authed(a.handleInputFinish))
	mux.HandleFunc("GET /api/terminal", a.handleTerminalWS)
	mux.HandleFunc("GET /api/chat", a.authed(a.handleChatList))
	mux.HandleFunc("POST /api/chat/new", a.chatRoute(a.handleChatNew))
	mux.HandleFunc("GET /api/chat/messages", a.chatRoute(a.handleChatMessages))
	mux.HandleFunc("POST /api/chat/send", a.chatRoute(a.handleChatSend))
	mux.HandleFunc("POST /api/chat/upload", a.chatRoute(a.handleChatUpload))
	mux.HandleFunc("GET /api/chat/events", a.chatRoute(a.handleChatEvents))
	mux.HandleFunc("POST /api/chat/stop", a.chatRoute(a.handleChatStop))
	mux.HandleFunc("POST /api/chat/delete", a.chatRoute(a.handleChatDelete))
	mux.HandleFunc("GET /api/push/status", a.authed(a.handlePushStatus))
	mux.HandleFunc("POST /api/push/subscribe", a.authed(a.handlePushSubscribe))
	mux.HandleFunc("POST /api/push/unsubscribe", a.authed(a.handlePushUnsubscribe))
	mux.HandleFunc("POST /api/push/test", a.authed(a.handlePushTest))
	if a.devices != nil {
		mux.HandleFunc("POST /api/device/enroll", a.handleDeviceEnroll)
		mux.HandleFunc("POST /api/device/unlock", a.device(a.handleDeviceUnlock))
		mux.HandleFunc("POST /api/device/push", a.device(a.handleDevicePush))
		mux.HandleFunc("POST /api/device/session/new", a.device(a.handleDeviceNewSession))
		mux.HandleFunc("POST /api/device/session/show", a.device(a.handleDeviceShowSession))
		mux.HandleFunc("GET /api/device/pending", a.device(a.handleDevicePending))
		mux.HandleFunc("GET /api/device/request", a.device(a.handleDeviceRequest))
		mux.HandleFunc("GET /api/device/session", a.device(a.handleDeviceSession))
		mux.HandleFunc("POST /api/device/receipt", a.device(a.handleDeviceReceipt))
		mux.HandleFunc("POST /api/device/decide", a.device(a.handleDeviceDecide))
		mux.HandleFunc("POST /api/device/node", a.deviceFromAnyNode(a.handleDeviceNode))
	}
	return a.securityHeaders(a.gate.Middleware(a.forgery(mux)))
}

func (a *App) serveIndex(w http.ResponseWriter, r *http.Request, staticFS fs.FS) {
	page, err := fs.ReadFile(staticFS, "index.html")
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	nonce, err := randomToken()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", a.csp+"; style-src-elem 'self' 'nonce-"+nonce+"'")
	h.Set("Content-Type", "text/html; charset=utf-8")
	page = bytes.ReplaceAll(page, []byte(styleNoncePlaceholder), []byte(nonce))
	page = bytes.ReplaceAll(page, []byte(buildPlaceholder), []byte(a.build))
	_, _ = w.Write(a.brand.fill(page, html.EscapeString))
}

func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", a.csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
			h.Set(buildHeader, a.build)
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) forgery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := r.Header.Get("Sec-Fetch-Site")
		// Device routes are for the native app: they carry a signature, not a
		// cookie, so anything a browser sends there is refused.
		if strings.HasPrefix(r.URL.Path, devicePrefix) {
			switch {
			case r.Method != http.MethodGet && r.Method != http.MethodPost:
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			case site != "" || r.Header.Get("Origin") != "":
				a.refuse(w, r, "browser request on a device route")
			default:
				next.ServeHTTP(w, r)
			}
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodPost) && a.nativeRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			if strings.HasPrefix(r.URL.Path, "/api/") && site != "" && site != "same-origin" {
				a.refuse(w, r, "cross-site api read")
				return
			}
		case http.MethodPost:
			switch {
			case r.Header.Get(requestHeader) != "1":
				a.refuse(w, r, "missing request header")
				return
			case r.Header.Get("Origin") != a.origin:
				a.refuse(w, r, "origin mismatch")
				return
			case site != "same-origin":
				a.refuse(w, r, "not same-origin")
				return
			}
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) refuse(w http.ResponseWriter, r *http.Request, why string) {
	a.log.Warn("forgery check refused", "reason", why, "path", r.URL.Path, "node", identityFrom(r).StableID)
	http.Error(w, "forbidden", http.StatusForbidden)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": cleanLine(msg)})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return readJSONLimit(w, r, v, maxBodyBytes)
}

func readJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad request")
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		writeError(w, http.StatusBadRequest, "bad request")
		return false
	}
	return true
}

func (a *App) authed(h func(http.ResponseWriter, *http.Request, Session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := a.sessionFor(r, r.Method == http.MethodPost && r.URL.Path != "/api/input/begin")
		if !ok {
			writeError(w, http.StatusUnauthorized, "locked")
			return
		}
		h(w, r, sess)
	}
}

func (a *App) sessionFor(r *http.Request, touch bool) (Session, bool) {
	token, native := bearerToken(r), true
	if token == "" {
		c, err := r.Cookie(sessionCookie)
		if err != nil {
			return Session{}, false
		}
		token, native = c.Value, false
	}
	node := identityFrom(r).StableID
	sess, fault := a.sessions.Get(token, node, touch)
	if fault == faultWrongNode {
		a.log.Warn("session presented from another node", "node", node)
	}
	if fault != faultNone || sess.Native != native || (native && !a.deviceLive(sess)) {
		return Session{}, false
	}
	return sess, true
}

var buildIDPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

func requestBuild(r *http.Request) string {
	if v := r.Header.Get(buildHeader); buildIDPattern.MatchString(v) {
		return v
	}
	return "?"
}

func validVia(via string) bool { return via == "tap" || via == "continue" || via == "retry" }

func viaLabel(via string) string {
	if via == "" {
		return "?"
	}
	return via
}

func parseAssertion(w http.ResponseWriter, r *http.Request) (*protocol.ParsedCredentialAssertionData, string, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		return nil, "", err
	}
	var extra struct {
		Via *string `json:"via"`
	}
	if err := json.Unmarshal(raw, &extra); err != nil {
		return nil, "", err
	}
	via := ""
	if extra.Via != nil {
		if !validVia(*extra.Via) {
			return nil, "", errors.New("bad via")
		}
		via = *extra.Via
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	return parsed, via, err
}

func (a *App) audit(sess Session, action string, kv ...any) {
	a.log.Info("action", append([]any{"action", action, "credential", sess.CredID}, kv...)...)
}

func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	_, unlocked := a.sessionFor(r, false)
	writeJSON(w, http.StatusOK, map[string]any{"enrolled": a.creds.Count() > 0, "unlocked": unlocked, "build": a.build})
}

func (a *App) endSession(id string) {
	a.sessions.Revoke(id)
	a.terms.closeSession(id, errTermLocked)
}

func (a *App) handleLock(w http.ResponseWriter, r *http.Request, s Session) {
	a.endSession(s.ID)
	http.SetCookie(w, expiredCookie())
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func sessionCookieFor(id string) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookie, Value: id, Path: "/", MaxAge: int(sessionMaximum.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	}
}

func expiredCookie() *http.Cookie {
	c := sessionCookieFor("")
	c.MaxAge = -1
	return c
}

func (a *App) handleClientError(w http.ResponseWriter, r *http.Request) {
	node := identityFrom(r).StableID
	if !a.errorLimit.Reserve(node) {
		writeError(w, http.StatusTooManyRequests, "too many reports; wait and retry")
		return
	}
	var body struct {
		Phase      string  `json:"phase"`
		Name       string  `json:"name"`
		Message    string  `json:"message"`
		Prefetched *bool   `json:"prefetched"`
		Via        *string `json:"via"`
		clientProbe
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Phase == "terminal" {
		body.Phase = "input"
	}
	if !slices.Contains([]string{"login", "input", "enroll"}, body.Phase) || (body.Via != nil && !validVia(*body.Via)) {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	fields := []any{"node", node, "phase", body.Phase, "name", clip(cleanLine(body.Name), clientErrorName), "message", clip(cleanLine(body.Message), clientErrorMessage), "build", requestBuild(r)}
	if body.Via != nil {
		fields = append(fields, "via", *body.Via)
	}
	if body.Prefetched != nil {
		fields = append(fields, "prefetched", *body.Prefetched)
	}
	fields = append(fields, body.logFields()...)
	a.log.Warn("passkey client error", fields...)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handleLoginBegin(w http.ResponseWriter, r *http.Request) {
	node := identityFrom(r).StableID
	if !a.loginLimit.Allow(node) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	if a.creds.Count() == 0 {
		writeError(w, http.StatusConflict, "no passkey is enrolled; run broker-web enroll on the host")
		return
	}
	assertion, data, err := a.wa.BeginLogin(a.creds.User(), webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		a.log.Error("begin login failed", "err", err)
		writeError(w, http.StatusInternalServerError, "could not start unlock")
		return
	}
	a.ceremonies.put(node, ceremony{kind: "login", data: *data})
	writeJSON(w, http.StatusOK, assertion)
}

func (a *App) handleLoginFinish(w http.ResponseWriter, r *http.Request) {
	node := identityFrom(r).StableID
	if !a.loginLimit.Allow(node) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	parsed, via, err := parseAssertion(w, r)
	if err != nil {
		a.loginLimit.Fail(node)
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	cer, ok := a.ceremonies.take(node, "login", parsed.Response.CollectedClientData.Challenge)
	if !ok {
		writeError(w, http.StatusBadRequest, errCeremonyGone)
		return
	}
	cred, err := a.wa.ValidateLogin(a.creds.User(), cer.data, parsed)
	if err != nil || cred.Authenticator.CloneWarning {
		a.loginLimit.Fail(node)
		a.log.Warn("unlock failed", "node", node, "err", fmt.Sprint(err))
		writeError(w, http.StatusUnauthorized, "unlock failed")
		return
	}
	if err := a.creds.RecordUse(cred); err != nil {
		a.log.Error("could not record credential use", "err", err)
		writeError(w, http.StatusInternalServerError, "could not complete unlock")
		return
	}
	if old, err := r.Cookie(sessionCookie); err == nil {
		a.endSession(old.Value)
	}
	sess, err := a.sessions.Create(credID(cred.ID), node)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not complete unlock")
		return
	}
	a.loginLimit.Reset(node)
	http.SetCookie(w, sessionCookieFor(sess.ID))
	a.audit(sess, "unlock", "node", node, "via", viaLabel(via), "build", requestBuild(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handleEnrollBegin(w http.ResponseWriter, r *http.Request) {
	node := identityFrom(r).StableID
	if !a.enrollLimit.Allow(node) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	var body struct {
		Code  string `json:"code"`
		Label string `json:"label"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !a.codes.Valid(body.Code) {
		a.enrollLimit.Fail(node)
		a.log.Warn("enrollment code refused", "node", node)
		writeError(w, http.StatusForbidden, "invalid or expired enrollment code")
		return
	}
	user := a.creds.User()
	creation, data, err := a.wa.BeginRegistration(user,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithExclusions(webauthn.Credentials(user.creds).CredentialDescriptors()),
	)
	if err != nil {
		a.log.Error("begin registration failed", "err", err)
		writeError(w, http.StatusInternalServerError, "could not start enrollment")
		return
	}
	a.ceremonies.put(node, ceremony{kind: "enroll", data: *data, code: body.Code, label: body.Label})
	writeJSON(w, http.StatusOK, creation)
}

func (a *App) handleEnrollFinish(w http.ResponseWriter, r *http.Request) {
	node := identityFrom(r).StableID
	if !a.enrollLimit.Allow(node) {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; wait and retry")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	parsed, err := protocol.ParseCredentialCreationResponse(r)
	if err != nil {
		a.enrollLimit.Fail(node)
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	cer, ok := a.ceremonies.take(node, "enroll", parsed.Response.CollectedClientData.Challenge)
	if !ok {
		writeError(w, http.StatusBadRequest, errCeremonyGone)
		return
	}
	cred, err := a.wa.CreateCredential(a.creds.User(), cer.data, parsed)
	if err != nil {
		a.enrollLimit.Fail(node)
		a.log.Warn("enrollment failed", "node", node, "err", err.Error())
		writeError(w, http.StatusBadRequest, "enrollment failed")
		return
	}
	if !a.codes.Consume(cer.code) {
		a.enrollLimit.Fail(node)
		writeError(w, http.StatusForbidden, "invalid or expired enrollment code")
		return
	}
	stored, err := a.creds.Add(*cred, cer.label)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not save the passkey")
		return
	}
	a.log.Info("passkey enrolled", "credential", stored.ID, "node", node)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": stored.ID})
}

func (a *App) snapshot() Snapshot {
	snap := a.broker.Snapshot()
	snap.AsksOff = a.ask.off()
	if a.panes == nil {
		return snap
	}
	for i := range snap.Pending {
		session := snap.Pending[i].Session
		if session == nil || session.Pane == "" {
			continue
		}
		if label := cleanLine(a.panes.ClaimedWorkspace(a.approvalSrc, session.Pane)); label != "" {
			session.Name, session.NameSource = label, "pane"
		}
	}
	return snap
}

type stateView struct {
	Snapshot
	InputGranted bool   `json:"inputGranted"`
	Build        string `json:"build"`
}

func (a *App) stateFor(s Session) stateView {
	return stateView{Snapshot: a.snapshot(), InputGranted: s.InputGranted, Build: a.build}
}

func (a *App) handleState(w http.ResponseWriter, r *http.Request, s Session) {
	writeJSON(w, http.StatusOK, a.stateFor(s))
}

func startSSE(w http.ResponseWriter) (write func(event string, v any) bool, ok bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	return func(event string, v any) bool {
		payload, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}, true
}

func (a *App) handleEvents(w http.ResponseWriter, r *http.Request, s Session) {
	node := identityFrom(r).StableID
	changes, cancel := a.broker.Subscribe()
	defer cancel()
	write, ok := startSSE(w)
	if !ok {
		return
	}
	current := func() (Session, bool) {
		sess, fault := a.sessions.Get(s.ID, node, false)
		return sess, fault == faultNone
	}
	if !write("state", a.stateFor(s)) {
		return
	}
	ticker := time.NewTicker(a.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-a.done:
			return
		case <-changes:
			sess, unlocked := current()
			if !unlocked {
				write("locked", map[string]bool{"locked": true})
				return
			}
			if !write("state", a.stateFor(sess)) {
				return
			}
		case <-ticker.C:
			if _, unlocked := current(); !unlocked {
				write("locked", map[string]bool{"locked": true})
				return
			}
			if !write("ping", map[string]any{}) {
				return
			}
		}
	}
}

func (a *App) brokerFailure(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, errNotPending), errors.Is(err, errNotQueued), errors.Is(err, errNotShownAlert), errors.Is(err, errNotShownAsk), errors.Is(err, errNotShownSignIn), errors.Is(err, errNotGrant), errors.Is(err, errStale), errors.Is(err, errNoAlways):
		status = http.StatusConflict
	case errors.Is(err, errBrokerDown):
		status = http.StatusServiceUnavailable
	}
	body := map[string]any{"ok": false, "error": cleanLine(err.Error())}
	switch {
	case errors.Is(err, errStale):
		body["code"] = "stale"
	case errors.Is(err, errNotPending) && a.broker.settled():
		body["code"] = "gone"
	}
	writeJSON(w, status, body)
}

func (a *App) decideHandler(decision string) func(http.ResponseWriter, *http.Request, Session) {
	return func(w http.ResponseWriter, r *http.Request, s Session) {
		var body struct {
			ID          int    `json:"id"`
			Fingerprint string `json:"fingerprint"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		if err := a.broker.Decide(body.ID, body.Fingerprint, decision); err != nil {
			a.brokerFailure(w, err)
			return
		}
		a.audit(s, decision, "request", body.ID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

const denyBatchLimit = 100

type batchResult struct {
	ID    int    `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (a *App) handleDenyBatch(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		Items []struct {
			ID          int    `json:"id"`
			Fingerprint string `json:"fingerprint"`
		} `json:"items"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Items) == 0 || len(body.Items) > denyBatchLimit {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	results := make([]batchResult, 0, len(body.Items))
	for _, item := range body.Items {
		if err := a.broker.Decide(item.ID, item.Fingerprint, "deny"); err != nil {
			results = append(results, batchResult{ID: item.ID, Error: cleanLine(err.Error())})
			continue
		}
		a.audit(s, "deny", "request", item.ID, "batch", len(body.Items))
		results = append(results, batchResult{ID: item.ID, OK: true})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
}

type grantRequest struct {
	RequestID   int    `json:"requestId"`
	Pattern     string `json:"pattern"`
	Duration    string `json:"duration"`
	Note        string `json:"note"`
	ScopeThis   bool   `json:"scopeThis"`
	Summary     string `json:"summary"`
	Fingerprint string `json:"fingerprint"`
}

func (g grantRequest) validate() string {
	switch {
	case utf8.RuneCountInString(g.Pattern) > patternLimit:
		return "pattern is longer than 500 characters"
	case utf8.RuneCountInString(g.Note) > noteLimit:
		return "note is longer than 200 characters"
	case utf8.RuneCountInString(g.Duration) > durationLimit:
		return "duration is longer than 32 characters"
	}
	return ""
}

func (a *App) draftFor(w http.ResponseWriter, g grantRequest) (grantDraft, bool) {
	if msg := g.validate(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return grantDraft{}, false
	}
	req, err := a.broker.PendingChecked(g.RequestID, g.Fingerprint)
	if err != nil {
		a.brokerFailure(w, err)
		return grantDraft{}, false
	}
	if !req.Grantable {
		a.brokerFailure(w, errNotGrant)
		return grantDraft{}, false
	}
	if g.ScopeThis && !scopeThisAllowed(&req) {
		writeError(w, http.StatusBadRequest, "this request cannot be pinned to its session")
		return grantDraft{}, false
	}
	return grantDraft{Request: req, Pattern: g.Pattern, Duration: g.Duration, Note: g.Note, ScopeThis: g.ScopeThis}, true
}

func (a *App) handleGrantPreview(w http.ResponseWriter, r *http.Request, s Session) {
	var body grantRequest
	if !readJSON(w, r, &body) {
		return
	}
	d, ok := a.draftFor(w, body)
	if !ok {
		return
	}
	summary, warn := d.fullSummary()
	lines := d.contextLines()
	if lines == nil {
		lines = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary, "warn": warn, "scope": d.scopeLine(), "context": lines})
}

func (a *App) handleGrantCreate(w http.ResponseWriter, r *http.Request, s Session) {
	var body grantRequest
	if !readJSON(w, r, &body) {
		return
	}
	d, ok := a.draftFor(w, body)
	if !ok {
		return
	}
	if summary, _ := d.fullSummary(); summary != body.Summary {
		writeError(w, http.StatusConflict, "the grant summary changed; review it and submit again")
		return
	}
	res, err := a.broker.GrantFromPending(r.Context(), d, body.Fingerprint)
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	if !res.OK {
		writeError(w, http.StatusUnprocessableEntity, res.Error)
		return
	}
	a.audit(s, "grant.create", "request", d.Request.RequestID, "pattern", cleanLine(d.Pattern))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) grantOp(w http.ResponseWriter, r *http.Request, s Session, frame map[string]any, name string) {
	res, err := a.broker.GrantOp(r.Context(), frame)
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	if !res.OK {
		writeError(w, http.StatusUnprocessableEntity, res.Error)
		return
	}
	a.audit(s, name, "grant", fmt.Sprint(frame["id"]))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handleGrantEdit(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		ID    string `json:"id"`
		Match string `json:"match"`
		Note  string `json:"note"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if msg := (grantRequest{Pattern: body.Match, Note: body.Note}).validate(); msg != "" || body.ID == "" {
		writeError(w, http.StatusBadRequest, "bad request: "+msg)
		return
	}
	a.grantOp(w, r, s, map[string]any{"type": "grant.edit", "id": body.ID, "match": body.Match, "note": body.Note}, "grant.edit")
}

func (a *App) handleGrantExtend(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		ID       string `json:"id"`
		Duration string `json:"duration"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if msg := (grantRequest{Duration: body.Duration}).validate(); msg != "" || body.ID == "" {
		writeError(w, http.StatusBadRequest, "bad request: "+msg)
		return
	}
	a.grantOp(w, r, s, map[string]any{"type": "grant.extend", "id": body.ID, "duration": durationWire(body.Duration)}, "grant.extend")
}

func (a *App) handleGrantRevoke(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		ID string `json:"id"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.ID == "" {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	a.grantOp(w, r, s, map[string]any{"type": "grant.revoke", "id": body.ID}, "grant.revoke")
}

func (a *App) handleMode(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		Mode     string `json:"mode"`
		Duration string `json:"duration"`
		Confirm  bool   `json:"confirm"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	var duration any
	switch body.Mode {
	case "lockdown":
	case "normal":
		if a.broker.Mode() != "normal" && !body.Confirm {
			writeError(w, http.StatusBadRequest, "leaving lockdown or bypass needs confirmation")
			return
		}
	case "bypass":
		if !body.Confirm || strings.TrimSpace(body.Duration) == "" {
			writeError(w, http.StatusBadRequest, "bypass needs a duration and confirmation")
			return
		}
		if utf8.RuneCountInString(body.Duration) > durationLimit {
			writeError(w, http.StatusBadRequest, "duration is longer than 32 characters")
			return
		}
		duration = durationWire(body.Duration)
	default:
		writeError(w, http.StatusBadRequest, "mode must be normal, bypass, or lockdown")
		return
	}
	res, err := a.broker.SetMode(r.Context(), body.Mode, duration)
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	if !res.OK {
		writeError(w, http.StatusUnprocessableEntity, res.Error)
		return
	}
	a.audit(s, "mode.set", "mode", body.Mode)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
