//go:build rexlive

package main

import "context"

func (r *rexLive) herdr(machines ...string) *Herdr {
	r.t.Helper()
	h := newHerdr(r.adapter, machines).WithMux(muxRex, rexAdapter)
	h.extraEnv = r.env()
	r.assertIsolatedEnv(h.env())
	return h
}

func (r *rexLive) newShell(h *Herdr, label, cwd string) string {
	r.t.Helper()
	out, stderr, err := h.exec(context.Background(), herdrCreateTimeout, "", "workspace", "create", "--cwd", cwd, "--label", label, "--no-focus")
	if err != nil {
		r.t.Fatalf("workspace create: %v %s", err, stderr)
	}
	pane, _, ok := parseCreatedPane(out)
	if !ok {
		r.t.Fatalf("workspace create named no pane: %s", out)
	}
	return pane
}

func (r *rexLive) newAgent(h *Herdr, label, cwd string) string {
	r.t.Helper()
	pane, err := h.StartSession(context.Background(), SessionSpec{Label: label, Cwd: cwd, Kind: "claude"})
	if err != nil {
		r.t.Fatalf("StartSession: %v", err)
	}
	return pane
}
