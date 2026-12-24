package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"broker/internal/asks"
	"broker/internal/audit"
	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/gcp"
	"broker/internal/grants"
	"broker/internal/hostexec"
	"broker/internal/jscompat"
	"broker/internal/modes"
	"broker/internal/op"
	"broker/internal/platform"
	"broker/internal/policy"
	"broker/internal/readclass"
	"broker/internal/repeatasks"
	"broker/internal/requestid"
	"broker/internal/session"
)

var (
	grantsRegexp = mustCompile(`^/grants(?:[/?]|$)`)
)

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

type Server struct {
	cfg        *config.Config
	policy     *policy.Engine
	modes      *modes.Manager
	requestIDs *requestid.IDs
	stores     *Stores
	sessions   *session.Tracker
	ops        *op.Manager
	aws        *aws.Manager
	gcp        *gcp.Manager
	host       *hostexec.HostExec
	classifier *readclass.Classifier
	pane       *Pane
	replayMu   sync.Mutex
	replaying  map[int64]bool
	Out        io.Writer
	Err        io.Writer
}

func NewServer(cfg *config.Config) *Server {
	ids, err := requestid.New(time.Now().UnixMilli())
	if err != nil {
		panic(err)
	}
	sys := platform.Current()
	tracker := session.NewTracker(session.Options{ExpectedUIDs: cfg.ExpectedUIDs(sys.LookupUID)})
	ops := op.New(cfg, os.Environ(), os.Stderr)
	s := &Server{cfg: cfg, policy: policy.NewEngine(cfg.PolicyPath, os.Stderr), modes: modes.New(), requestIDs: ids, sessions: tracker, ops: ops, aws: aws.FromConfig(cfg, os.Stderr), gcp: gcp.FromConfig(cfg, os.Stderr), host: hostexec.New(cfg, ops, cfg.PinnedCwd), classifier: readclass.New(cfg.Site), replaying: map[int64]bool{}, Out: os.Stdout, Err: os.Stderr}
	s.modes.OnEnterLockdown(func() {
		if n := s.aws.FlushCache(); n > 0 {
			fmt.Fprintf(s.Out, "[aws] lockdown — dropped %d cached credential set(s)\n", n)
		}
	})
	s.modes.OnEnterLockdown(func() {
		if n := s.gcp.FlushCache(); n > 0 {
			fmt.Fprintf(s.Out, "[gcp] lockdown — dropped %d cached token(s)\n", n)
		}
	})
	s.modes.OnEnterLockdown(func() {
		if n := ops.DropHeldReads(); n > 0 {
			fmt.Fprintf(s.Out, "[op] lockdown — dropped %d held environment read(s)\n", n)
		}
	})
	return s
}

func (s *Server) observeSession(ctx context.Context, claimed session.Claim, arrived platform.Arrival) session.Resolved {
	caller, found := CallerFrom(ctx)
	if !found {
		caller = Caller{Err: platform.ErrNoPeer}
	}
	return s.sessions.Observe(caller.Peer, caller.Err, claimed, arrived)
}

func sendJSON(w http.ResponseWriter, status int, body any) {
	text, err := jscompat.Marshal(body)
	if err != nil {
		status = http.StatusInternalServerError
		text = `{"error":"response could not be encoded"}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

func (s *Server) stderr() io.Writer { return s.Err }

func (s *Server) attach(stdout, stderr io.Writer) {
	s.Out, s.Err = stdout, stderr
	s.ops.Stderr = stderr
	s.stores = NewStores(s.cfg, s.policy, s.modes, stderr)
	s.stores.OnGrantEvent = func(op, id string) { s.pane.broadcastGrants(op, id) }
	s.pane = newPane(s.cfg.ApproveSocket, s.stores.Grants, paneServices{
		audit: s.stores.Audit,
		modes: s.modes,
		auditMode: func(status modes.Status, reason string) {
			s.stores.Audit.Log(context.Background(), audit.Plain(isoNow(), 0, "mode "+string(status.Mode), "mode", reason, string(status.Mode)))
		},
		onAllowAlways: func(argv []string) policy.Commit {
			return policy.CommitAllowAlways(argv, s.policy.AddAllowRule)
		},
		repeatAsks: func(days any) (*jscompat.Object, error) {
			return repeatasks.Run(s.cfg.AuditPath, days, s.policy, s.classifier, func() int64 { return time.Now().UnixMilli() })
		},
		gcpCode: s.gcp.SubmitCode,
		queue:   queueAdapter{s},
		alerts:  &alertControl{store: s.stores.Alerts, deviceCodes: s.stores.DeviceCodes},
		asks:    s.stores.Asks,
	}, stdout, stderr)
	s.stores.Queue.OnChange(s.pane.broadcastQueue)
	s.stores.Alerts.OnChange(s.pane.broadcastAlerts)
	s.stores.DeviceCodes.OnChange(s.pane.broadcastDeviceCodes)
	s.stores.Asks.OnChange(s.pane.broadcastAsks)
}

func (s *Server) serveExec(w http.ResponseWriter, req *http.Request) {
	caller, _ := CallerFrom(req.Context())
	raw, err := readBody(w, req, maxExecBody)
	if err != nil {
		sendError(w, err)
		return
	}
	body, err := parseBody(raw)
	if err != nil {
		sendJSON(w, http.StatusInternalServerError, object("error", err.Error()))
		return
	}
	if message, refused := grants.ExecSocketRefusal(body); refused {
		sendJSON(w, http.StatusForbidden, object("error", message))
		return
	}
	message, tooLarge, err := execSizeError(newRequest(body))
	if err != nil {
		sendError(w, err)
		return
	}
	if tooLarge {
		sendTooLarge(w, message)
		return
	}
	holder := &audit.Session{Status: "unverified"}
	c := &call{s: s, logCtx: audit.WithSession(context.Background(), holder), sess: session.UnverifiedSession("")}
	c.resolve = func(r request) session.Resolved {
		herdr := r.value("herdrPane")
		var resolved session.Resolved
		if caller.ArrivalErr != nil {
			pane, _ := session.SanitizeHerdrPane(herdr)
			resolved = session.UnverifiedSession(pane)
		} else {
			resolved = s.observeSession(req.Context(), session.Claim{Session: r.value("session"), HerdrPane: herdr}, caller.Arrival)
		}
		session.AssignAudit(holder, resolved.Audit)
		return resolved
	}
	res, err := s.handleExec(c, newRequest(body), body == nil)
	if err != nil {
		sendJSON(w, http.StatusInternalServerError, object("error", err.Error()))
		return
	}
	sendJSON(w, res.status, res.body)
}

func (s *Server) serveAsk(w http.ResponseWriter, req *http.Request) {
	filer := func() (asks.Filer, bool) {
		caller, found := CallerFrom(req.Context())
		if !found || caller.Err != nil {
			return asks.Filer{}, false
		}
		unit, ok := platform.FilerUnit(caller.Peer)
		return asks.Filer{Unit: unit, Pid: caller.Peer.PID}, ok
	}
	res, err := asks.Handle(s.stores.Asks, req.RequestURI, filer, func() ([]byte, error) { return readBody(w, req, maxBody) })
	if err != nil {
		sendError(w, err)
		return
	}
	sendJSON(w, res.Status, res.Body)
}

func (s *Server) servePolicy(w http.ResponseWriter) {
	dump := s.policy.Dump()
	dump.Set("grants", itemsOf(s.stores.Grants.List()))
	sendJSON(w, http.StatusOK, dump)
}

func (s *Server) serveNotify(w http.ResponseWriter, req *http.Request) {
	caller, _ := CallerFrom(req.Context())
	raw, err := readBody(w, req, maxBody)
	if err != nil {
		sendError(w, err)
		return
	}
	body, err := parseBody(raw)
	if err != nil {
		sendJSON(w, http.StatusInternalServerError, object("error", err.Error()))
		return
	}
	res, err := s.notify(req, body, caller.Arrival)
	if err != nil {
		sendJSON(w, http.StatusInternalServerError, object("error", err.Error()))
		return
	}
	sendJSON(w, res.status, res.body)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	defer func() {
		if r := recover(); r != nil {
			sendJSON(w, http.StatusInternalServerError, object("error", fmt.Sprint(r)))
		}
	}()
	method, url := req.Method, req.RequestURI
	switch {
	case method == "POST" && url == "/exec":
		s.serveExec(w, req)
	case asks.IsRoute(method, url):
		s.serveAsk(w, req)
	case method == "GET" && url == "/status":
		sendJSON(w, http.StatusOK, statusBody(s.ops, s.policy, s.modes, s.requestIDs, s.sessions))
	case method == "GET" && url == "/policy":
		s.servePolicy(w)
	case grantsRegexp.Test(url):
		if method == "GET" && url == "/grants" {
			sendJSON(w, http.StatusOK, object("grants", itemsOf(s.stores.Grants.List())))
		} else {
			sendJSON(w, http.StatusForbidden, object("error", grants.WriteRefused))
		}
	case method == "GET" && url == "/aws/profiles":
		s.awsProfiles(w)
	case method == "GET" && url == "/gcp/profiles":
		s.gcpProfiles(w)
	case method == "POST" && url == "/notify":
		s.serveNotify(w, req)
	default:
		sendJSON(w, http.StatusNotFound, object("error", "Not found"))
	}
}
