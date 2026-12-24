package daemon

import (
	"errors"
	"net/http"

	"broker/internal/alerts"
	"broker/internal/audit"
	"broker/internal/jscompat"
	"broker/internal/platform"
	"broker/internal/session"
)

func alertLabel(l session.Label) alerts.Label {
	out := alerts.Label{Status: string(l.Status)}
	if l.ID != "" {
		id := l.ID
		out.ID = &id
	}
	if l.HerdrPane != "" {
		pane := l.HerdrPane
		out.HerdrPane = &pane
	}
	return out
}

func (s *Server) notify(req *http.Request, body any, arrival platform.Arrival) (reply, error) {
	if body == nil {
		return reply{}, errors.New("Cannot read properties of null (reading 'text')")
	}
	var text string
	if o, ok := body.(*jscompat.Object); ok {
		if v, _ := o.Get("text"); v != nil {
			text, _ = v.(string)
		}
	}
	if text == "" {
		return reply{400, object("error", "notify requires { text: string }")}, nil
	}
	resolved := s.observeSession(req.Context(), session.Claim{}, arrival)
	label := alertLabel(resolved.Label)
	added, stored, err := s.stores.Alerts.Add(text, alerts.Peer(label), alerts.CallerKey(label))
	if err != nil {
		return reply{}, err
	}
	requestID, err := s.requestIDs.Next()
	if err != nil {
		return reply{}, err
	}
	who := "unverified"
	if label.ID != nil {
		who = *label.ID
	}
	mode := string(s.modes.Current())
	if !stored {
		s.stores.Audit.Log(req.Context(), audit.Plain(isoNow(), requestID, "notify", "deny", "notify rate limit ("+who+")", mode))
		return reply{429, object("error", "too many notifications; slow down")}, nil
	}
	id, _ := added.Get("id")
	idText, _ := id.(string)
	chars := float64(jscompat.Len(text))
	s.stores.Audit.Log(req.Context(), audit.Plain(isoNow(), requestID, "notify", "allow", "alert "+idText+" stored ("+jscompat.FormatNumber(chars)+" chars) from "+who, mode))
	return reply{200, object("stored", true, "delivered", s.pane.alertSubscribers() > 0, "id", idText, "chars", chars)}, nil
}
