package op

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"broker/internal/childproc"
	"broker/internal/config"
	"broker/internal/jscompat"
)

func nowMillis() int64 { return time.Now().UnixMilli() }

type readLog struct {
	order []string
	times map[string][]float64
}

func newReadLog() *readLog { return &readLog{times: map[string][]float64{}} }

func (l *readLog) accounts() []string {
	o := jscompat.NewObject()
	for _, a := range l.order {
		o.Set(a, nil)
	}
	return o.Keys()
}

func (l *readLog) set(account string, times []float64) {
	if _, ok := l.times[account]; !ok {
		l.order = append(l.order, account)
	}
	l.times[account] = times
}

func (m *Manager) statePath() string {
	if v, ok := m.lookup("OP_READ_STATE_PATH"); ok && v != "" {
		return v
	}
	audit := filepath.Join(m.cfg.Cwd, "run", "audit.jsonl")
	if v, ok := m.lookup("AUDIT_PATH"); ok && v != "" {
		audit = v
	}
	return filepath.Join(config.Dirname(audit), "op-reads.json")
}

func finiteTimes(v any) ([]float64, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := []float64{}
	for _, item := range list {
		if n, isNumber := item.(float64); isNumber && !isInfOrNaN(n) {
			out = append(out, n)
		}
	}
	return out, true
}

func isInfOrNaN(n float64) bool { return math.IsNaN(n) || math.IsInf(n, 0) }

func (m *Manager) loadReadLogLocked() *readLog {
	if m.readLog != nil {
		return m.readLog
	}
	m.readLog = newReadLog()
	path := m.statePath()
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.Warn("[op] read-count state unreadable, starting empty: " + childproc.FSMessage(err, "open", path))
		}
		return m.readLog
	}
	parsed, parseErr := jscompat.Parse(jscompat.DecodeUTF8(data))
	if parseErr != nil {
		m.Warn("[op] read-count state unreadable, starting empty: " + parseErr.Error())
		return m.readLog
	}
	switch root := parsed.(type) {
	case nil:
		m.Warn("[op] read-count state unreadable, starting empty: Cannot convert undefined or null to object")
	case *jscompat.Object:
		for _, account := range root.Keys() {
			v, _ := root.Get(account)
			if times, ok := finiteTimes(v); ok {
				m.readLog.set(account, times)
			}
		}
	case []any:
		for i, v := range root {
			if times, ok := finiteTimes(v); ok {
				m.readLog.set(strconv.Itoa(i), times)
			}
		}
	}
	return m.readLog
}

func (m *Manager) saveReadLogLocked(log *readLog) {
	target := m.statePath()
	tmp := target + ".tmp." + strconv.Itoa(os.Getpid())
	out := jscompat.NewObject()
	for _, account := range log.order {
		times := make([]any, len(log.times[account]))
		for i, t := range log.times[account] {
			times[i] = t
		}
		out.Set(account, times)
	}
	text, err := jscompat.Marshal(out)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(target), 0o700)
	}
	if err == nil {
		err = os.WriteFile(tmp, jscompat.ToUTF8(text), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, target)
	}
	if err != nil {
		_ = os.Remove(tmp)
		m.Warn("[op] read-count state write failed: " + childproc.FSMessage(err, "open", target))
	}
}

func minutes(ms float64) string {
	return jscompat.FormatNumber(math.Max(1, math.Ceil(ms/60_000)))
}

func isoTime(ms float64) (string, error) {
	text, ok := jscompat.ISOString(ms)
	if !ok {
		return "", errors.New("Invalid time value")
	}
	return text, nil
}

func opError(message string) error { return &Error{Message: message} }

func (m *Manager) ReserveOpCall(account, what string) error {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if until := m.cooldowns[account]; now < until {
		at, err := isoTime(until)
		if err != nil {
			return err
		}
		return opError("1Password account '" + account + "' was rate limited; op not invoked for " + what +
			" during the cooldown. Retry in " + minutes(until-now) + " min (at " + at + ").")
	}
	log := m.loadReadLogLocked()
	day := []float64{}
	for _, t := range log.times[account] {
		if now-t < dayMs {
			day = append(day, t)
		}
	}
	windowMs := m.budgetWindow()
	recent := []float64{}
	for _, t := range day {
		if now-t < windowMs {
			recent = append(recent, t)
		}
	}
	if max := m.budgetMax(); max > 0 && float64(len(recent)) >= max {
		frees := recent[0] + windowMs
		at, err := isoTime(frees)
		if err != nil {
			return err
		}
		return opError("1Password read budget exhausted for account '" + account + "': " + strconv.Itoa(len(recent)) + " op reads in the last " +
			minutes(windowMs) + " min (limit " + jscompat.FormatNumber(max) + "); op not invoked for " + what + ". " +
			"Next read allowed in " + minutes(frees-now) + " min (at " + at + ").")
	}
	if daily := m.dailyMax(account); daily > 0 && float64(len(day)) >= daily {
		frees := day[0] + dayMs
		at, err := isoTime(frees)
		if err != nil {
			return err
		}
		return opError("1Password daily read budget exhausted for account '" + account + "': " + strconv.Itoa(len(day)) + " op reads in the last " +
			"24 h (limit " + jscompat.FormatNumber(daily) + "); op not invoked for " + what + ". " +
			"Next read allowed in " + minutes(frees-now) + " min (at " + at + ").")
	}
	day = append(day, now)
	log.set(account, day)
	m.saveReadLogLocked(log)
	return nil
}

type Pattern int

const (
	AnyRateLimit Pattern = iota
	ReportedByOp
)

var (
	rateLimited         = mustCompile(`rate.?limit|too many requests|\(429\)`)
	rateLimitReportedBy = mustCompile(`\[error\][^\n]*(rate.?limit|too many requests|\(429\))`)
)

func (m *Manager) StartCooldownIfRateLimited(account, output string, pattern Pattern) {
	cooldown := m.cooldown()
	if cooldown <= 0 {
		return
	}
	re := rateLimited
	if pattern == ReportedByOp {
		re = rateLimitReportedBy
	}
	if re.Test(asciiLower(output)) {
		until := m.now() + cooldown
		m.mu.Lock()
		m.cooldowns[account] = until
		m.mu.Unlock()
	}
}
