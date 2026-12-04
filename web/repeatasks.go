package main

import (
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	repeatDefaultDays = 7
	repeatMaxDays     = 30
	repeatMaxArgv     = 256
	repeatCommandMax  = 1200
	repeatShapeMax    = 200
	repeatTextMax     = 400
)

type repeatSessionWire struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	HerdrPane string `json:"herdrPane"`
	Claims    string `json:"claims"`
}

type repeatExampleWire struct {
	Command string `json:"command"`
	Count   int    `json:"count"`
}

type repeatGroupWire struct {
	Shape         string              `json:"shape"`
	Tool          string              `json:"tool"`
	Count         int                 `json:"count"`
	Approved      int                 `json:"approved"`
	Denied        int                 `json:"denied"`
	TimedOut      int                 `json:"timedOut"`
	FirstAt       string              `json:"firstAt"`
	LastAt        string              `json:"lastAt"`
	Distinct      int                 `json:"distinctCommands"`
	Examples      []repeatExampleWire `json:"examples"`
	Argv          []string            `json:"argv"`
	ArgvCount     int                 `json:"argvCount"`
	Truncated     bool                `json:"truncated"`
	LatestCommand string              `json:"latestCommand"`
	Creds         []string            `json:"creds"`
	Profile       string              `json:"profile"`
	AWSProfile    string              `json:"awsProfile"`
	Session       *repeatSessionWire  `json:"session"`
	AutoNow       bool                `json:"autoNow"`
	AutoRefusal   string              `json:"autoRefusal"`
	Grantable     bool                `json:"grantable"`
	GrantRefusal  string              `json:"grantRefusal"`
}

type repeatAsksWire struct {
	Days   int               `json:"days"`
	Total  int               `json:"total"`
	Groups []repeatGroupWire `json:"groups"`
}

type RepeatExample struct {
	Command string `json:"command"`
	Count   int    `json:"count"`
}

type RepeatView struct {
	Shape        string          `json:"shape"`
	Tool         string          `json:"tool"`
	Count        int             `json:"count"`
	Approved     int             `json:"approved"`
	Denied       int             `json:"denied"`
	TimedOut     int             `json:"timedOut"`
	FirstAt      string          `json:"firstAt"`
	LastAt       string          `json:"lastAt"`
	Distinct     int             `json:"distinct"`
	Examples     []RepeatExample `json:"examples"`
	Command      string          `json:"command"`
	Argv         []string        `json:"argv"`
	Latest       string          `json:"latest"`
	ArgvCount    int             `json:"argvCount"`
	Creds        []string        `json:"creds"`
	Profile      string          `json:"profile"`
	AWSProfile   string          `json:"awsProfile"`
	Session      *PendingSession `json:"session"`
	AutoNow      bool            `json:"autoNow"`
	Refusal      string          `json:"refusal"`
	RefusalFull  string          `json:"refusalFull"`
	Grantable    bool            `json:"grantable"`
	GrantRefusal string          `json:"grantRefusal"`
	Prefill      string          `json:"prefill"`
	PrefillNote  string          `json:"prefillNote"`
	Advice       *AdviceView     `json:"advice"`
}

var refusalShorts = []struct{ contains, short string }{
	{"autoApproveReads is off", "auto-read is off"},
	{"explicit policy rule", "a policy rule decides"},
	{"is not an allowlisted read prefix", "not a known read"},
	{"root request", "root"},
	{"AWS profile", "uses an AWS profile"},
	{"secret", "may print a secret"},
	{"credential", "has credentials"},
	{"may only carry", "has credentials"},
	{"policy does not allow", "has credentials"},
	{"is never auto-approved", "never auto-read"},
	{"option ", "has options"},
	{"local file", "reads a local file"},
	{"Allow Always would refuse", "no safe prefix"},
}

func shortRefusal(full string) string {
	clean := cleanLine(full)
	for _, r := range refusalShorts {
		if strings.Contains(clean, r.contains) {
			return r.short
		}
	}
	return clampRunes(clean, 28)
}

func clampRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}

func cleanList(in []string, limit int) []string {
	out := []string{}
	for _, s := range in {
		if len(out) == limit {
			break
		}
		if c := clampRunes(cleanLine(s), 64); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func repeatArgv(in []string) ([]string, bool) {
	if len(in) > repeatMaxArgv {
		return in[:repeatMaxArgv], true
	}
	return in, false
}

func presentRepeat(g repeatGroupWire, advice *AdviceView) RepeatView {
	argv, cut := repeatArgv(g.Argv)
	prefill, note := patternPrefill(argv)
	if cut || g.Truncated {
		prefill, note = "", "this command is too long to grant exactly. Type the pattern before creating."
		cut = true
	}
	v := RepeatView{
		Shape:        clampRunes(cleanLine(g.Shape), repeatShapeMax),
		Tool:         clampRunes(cleanLine(g.Tool), 64),
		Count:        g.Count,
		Approved:     g.Approved,
		Denied:       g.Denied,
		TimedOut:     g.TimedOut,
		FirstAt:      cleanLine(g.FirstAt),
		LastAt:       cleanLine(g.LastAt),
		Distinct:     g.Distinct,
		Examples:     []RepeatExample{},
		Command:      clampRunes(quoteArgv(argv), repeatCommandMax),
		Latest:       clampRunes(cleanLine(g.LatestCommand), repeatCommandMax),
		ArgvCount:    g.ArgvCount,
		Argv:         cleanLines(argv),
		Creds:        cleanList(g.Creds, newGrantMaxCreds),
		Profile:      clampRunes(cleanLine(g.Profile), 64),
		AWSProfile:   clampRunes(cleanLine(g.AWSProfile), 64),
		AutoNow:      g.AutoNow,
		Grantable:    g.Grantable && note == "",
		GrantRefusal: clampRunes(cleanLine(g.GrantRefusal), repeatTextMax),
		Prefill:      cleanLine(prefill),
		PrefillNote:  note,
		Advice:       advice,
	}
	if cut {
		v.Argv = []string{}
	}
	if !v.AutoNow {
		v.RefusalFull = clampRunes(cleanLine(g.AutoRefusal), repeatTextMax)
		v.Refusal = shortRefusal(g.AutoRefusal)
	}
	if v.Grantable == false && v.GrantRefusal == "" && note != "" {
		v.GrantRefusal = note
	}
	for _, e := range g.Examples {
		if len(v.Examples) == 5 {
			break
		}
		v.Examples = append(v.Examples, RepeatExample{Command: clampRunes(cleanLine(e.Command), repeatCommandMax), Count: e.Count})
	}
	if g.Session != nil {
		v.Session = pendingSession(&approvalSession{ID: g.Session.ID, Status: g.Session.Status, HerdrPane: g.Session.HerdrPane, Claims: g.Session.Claims})
	}
	return v
}

func (a *App) handleRepeatAsks(w http.ResponseWriter, r *http.Request, s Session) {
	days := repeatDefaultDays
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > repeatMaxDays {
			writeError(w, http.StatusBadRequest, "days must be a whole number from 1 to 30")
			return
		}
		days = n
	}
	wire, err := a.broker.RepeatAsks(r.Context(), days)
	if err != nil {
		a.brokerFailure(w, err)
		return
	}
	views := make([]RepeatView, 0, len(wire.Groups))
	listing := map[string][]string{}
	for _, g := range wire.Groups {
		v := presentRepeat(g, nil)
		if len(v.Argv) > 0 {
			listing[v.Shape] = v.Argv
			if a.advisor != nil {
				v.Advice = a.advisor.View(v.Shape, v.Argv)
			}
		}
		views = append(views, v)
	}
	a.listing.set(listing)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"days":      days,
		"total":     wire.Total,
		"serverNow": a.clock().UnixMilli(),
		"advisor":   a.advisor != nil,
		"groups":    views,
	})
}
