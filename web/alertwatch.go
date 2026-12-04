package main

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// alertWatch decides which alerts are new. Its watermark file keeps a restart
// from replaying alerts, and the first start from pushing the backlog.
type alertWatch struct {
	path   string
	mark   int64
	known  bool
	saved  int64
	onDisk bool
	seen   map[string]bool
	order  []string
	seeded bool
}

func newAlertWatch() *alertWatch { return &alertWatch{seen: map[string]bool{}} }

func (w *alertWatch) use(path string) {
	w.path = path
	w.mark, w.known = readWatermark(path)
	w.saved, w.onDisk = w.mark, w.known
}

func readWatermark(path string) (int64, bool) {
	info, err := os.Stat(path)
	if err != nil || refuseLooseFile(path, info) != nil {
		return 0, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// save writes the watermark, kept below the oldest alert still held back (0 for
// none), so a restart offers that alert again.
func (w *alertWatch) save(held int64, log *slog.Logger) {
	mark := w.mark
	if held > 0 {
		mark = min(mark, held-1)
	}
	if w.path == "" || !w.known || (w.onDisk && mark == w.saved) {
		return
	}
	if err := writeFileAtomic(w.path, []byte(strconv.FormatInt(mark, 10)+"\n")); err != nil {
		log.Warn("could not save the alert watermark", "err", cleanLine(err.Error()))
		return
	}
	w.saved, w.onDisk = mark, true
}

func (w *alertWatch) remember(id string) {
	w.seen[id] = true
	w.order = append(w.order, id)
	if len(w.order) > seenAlertsKept {
		delete(w.seen, w.order[0])
		w.order = w.order[1:]
	}
}

// fresh lists the new alerts. The caller saves once it knows what it holds back.
func (w *alertWatch) fresh(st PushState, now time.Time) []string {
	if !st.Connected || !st.AlertsReady {
		return nil
	}
	var out []string
	seeding := !w.seeded
	top := w.mark
	for _, a := range st.Alerts {
		top = max(top, a.At)
		if w.seen[a.ID] {
			continue
		}
		w.remember(a.ID)
		if !seeding || (w.known && a.At > w.mark) {
			out = append(out, a.ID)
		}
	}
	if seeding && !w.known && top == 0 {
		top = now.UnixMilli()
	}
	if top > w.mark || !w.known {
		w.mark, w.known = top, true
	}
	w.seeded = true
	return out
}
