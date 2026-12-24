package aws

import "net/http"

func Scrub(text, token string) string { return scrub(text, token) }

func NewHTTPClient() *http.Client { return newHTTPClient() }

func RefuseRedirect(req *http.Request, via []*http.Request) error { return refuseRedirect(req, via) }

func LoopbackURL(raw string) (string, bool) { return loopbackURL(raw) }
