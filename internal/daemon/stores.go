package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"broker/internal/alerts"
	"broker/internal/asks"
	"broker/internal/audit"
	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/modes"
	"broker/internal/platform"
	"broker/internal/policy"
	"broker/internal/queue"
	"broker/internal/session"
)

const pruneIntervalMs = 30_000

type Stores struct {
	Audit       *audit.Logger
	Queue       *queue.Store
	Asks        *asks.Store
	Alerts      *alerts.Store
	DeviceCodes *alerts.DeviceCodes
	Grants      *grants.Store

	OnGrantEvent func(op, id string)
}

func isoNow() string {
	text, _ := jscompat.ISOString(float64(time.Now().UnixMilli()))
	return text
}

func number(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}

func NewStores(cfg *config.Config, engine *policy.Engine, mode *modes.Manager, stderr io.Writer) *Stores {
	auditLog := audit.NewLogger(cfg.AuditPath, stderr)
	q := queue.New(cfg.QueuePath, queue.Hooks{
		TTLMs: cfg.QueueTTLMs,
		OnExpired: func(e *jscompat.Object) {
			id, _ := e.Get("id")
			action, _ := e.Get("fullCommand")
			reason, hasReason := e.Get("reason")
			if !hasReason {
				reason = audit.Unset
			}
			profile, awsProfile := optional(e, "profile"), optional(e, "awsProfile")
			var credentials []string
			if list, ok := optionalValue(e, "credentials").([]any); ok {
				for _, c := range list {
					if s, isString := c.(string); isString {
						credentials = append(credentials, s)
					}
				}
			}
			actionText, _ := action.(string)
			queuedAt, _ := e.Get("queuedAt")
			queuedText, _ := queuedAt.(string)
			ttl := jscompat.FormatNumber(cfg.QueueTTLMs)
			auditLog.Log(context.Background(), audit.QueueExpired(isoNow(), number(id), actionText, reason, profile, awsProfile, credentials,
				"queue-expired", "queued "+queuedText+", not decided within "+ttl+"ms; never run", string(mode.Current())))
		},
	})
	askStore := asks.New(cfg.AsksPath, asks.Hooks{
		TTLMs:      cfg.AskTTLMs,
		FilerUnits: cfg.AskFilerUnits,
		Refusal: func() string {
			if mode.Current() == modes.Lockdown {
				return "Proxy is in lockdown mode"
			}
			return ""
		},
		OnRefused: func(filer asks.Filer, msg string) {
			auditLog.Log(context.Background(), audit.Plain(isoNow(), 0, "ask", "ask-refused", fmt.Sprintf("%s filer=%s pid=%d", msg, filer.Unit, filer.Pid), string(mode.Current())))
		},
		OnEvent: func(kind string, ask *jscompat.Object, detail string) {
			id, _ := ask.Get("id")
			text, _ := id.(string)
			auditLog.Log(context.Background(), audit.Plain(isoNow(), 0, "ask "+text, kind, detail, string(mode.Current())))
		},
	})
	alertStore := alerts.New(cfg.AlertsPath)
	stores := &Stores{Audit: auditLog, Queue: q, Asks: askStore, Alerts: alertStore, DeviceCodes: alerts.NewDeviceCodes(alerts.DeviceCodeTTL)}
	stores.Grants = grants.New(cfg.GrantsPath, grants.Hooks{
		AwsAllowed:  func(name string) bool { return engine.EvaluateAwsProfile(name) != policy.Deny },
		AwsIdentity: aws.Identity(cfg.AwsConfigFile),
		GcpAllowed:  func(name string) bool { return engine.EvaluateGcpProfile(name) != policy.Deny },
		GcpIdentity: func(name string) (string, string, bool) {
			profile, ok := engine.ResolveGcpProfile(name)
			return profile.ServiceAccount, profile.Project, ok
		},
		FileAction: func(argv []string) policy.Action {
			return engine.FileAction(policy.Argv(argv), policy.CredentialRequest{})
		},
		SessionAlive: session.AliveFunc(platform.Current()),
		OnEvent: func(op string, g *jscompat.Object, requestID *int64) {
			var id int64
			if requestID != nil {
				id = *requestID
			}
			match, _ := g.Get("match")
			matchText, _ := match.(string)
			gid, _ := g.Get("id")
			gidText, _ := gid.(string)
			creds := []string{}
			if list, ok := optionalValue(g, "creds").([]any); ok {
				for _, c := range list {
					if s, isString := c.(string); isString {
						creds = append(creds, s)
					}
				}
			}
			event := audit.GrantEvent(isoNow(), id, "grant "+op+": "+matchText, optional(g, "profile"), optional(g, "awsProfile"), creds,
				"grant-"+op, stores.Grants.AuditReason(g), string(mode.Current()), gidText)
			if gcpName, ok := optionalValue(g, "gcpProfile").(string); ok && gcpName != "" {
				event.Set("gcpProfile", gcpName).Set("gcpServiceAccount", optional(g, "gcpServiceAccount")).Set("gcpProject", optional(g, "gcpProject"))
			}
			auditLog.Log(context.Background(), event)
			if stores.OnGrantEvent != nil {
				stores.OnGrantEvent(op, gidText)
			}
		},
	})
	return stores
}

func optionalValue(o *jscompat.Object, key string) any {
	v, _ := o.Get(key)
	return v
}

func optional(o *jscompat.Object, key string) any {
	if v, ok := o.Get(key); ok {
		if _, isString := v.(string); isString {
			return v
		}
	}
	return audit.Unset
}

func (s *Stores) Start(cfg *config.Config) {
	s.Grants.Load()
	s.Asks.Load()
	every(pruneIntervalMs, s.Grants.Prune)
	every(pruneIntervalMs, s.Asks.Prune)
	queueEvery := cfg.QueueTTLMs
	if queueEvery < 1000 {
		queueEvery = 1000
	}
	if queueEvery > pruneIntervalMs {
		queueEvery = pruneIntervalMs
	}
	every(int64(queueEvery), func() {
		if _, err := s.Queue.Prune(); err != nil {
			fmt.Fprintln(os.Stderr, "[queue] prune failed:", err)
		}
	})
}

func every(ms int64, fn func()) {
	go func() {
		ticker := time.NewTicker(time.Duration(ms) * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			fn()
		}
	}()
}
