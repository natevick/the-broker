# internal/daemon

The HTTP server on `exec.sock` and the approval socket `approve.sock`: `src/index.ts` and `src/paneapproval.ts`.

## Layout

- `server.go`: routes, matched on exact method and raw URL, and the wiring of the stores to the pane (`attach`). A panic in a handler is a 500 `{"error"}`.
- `exec.go`: `handleExec`, one function in the order of `handleExec` in `src/index.ts`. `execpaths.go` holds the `sudo`, `writeFile`, `policyWrite` and `awsLogin` paths. `replay.go` runs queued entries after an approval.
- `request.go`: the request body as a `jscompat.Object`, with JS truthiness and `in` semantics. Wrong JSON types are behaviour, so the body is never decoded into a struct.
- `pane.go`, `paneclient.go`, `approvalreq.go`: the approval socket and the frames sent on it.
- `notify.go`: `/notify`.

## Decisions

- Locking is fine-grained, not one daemon lock. Each store has its own mutex and calls its change hooks outside it. `Pane.mu` is a leaf: it is never held while a store is called.
- Each pane client has its own ordered write queue and a writer goroutine, so a slow client never blocks a broadcast or another client. Frames to one client keep their order.
- The wait for an approval is not tied to the request's context. TypeScript's wait outlives a client that hangs up, and the queue replay relies on it.
- The arrival (`platform.Arrival`) is read before the body. When the read fails the request is resolved as `session.UnverifiedSession(pane)`; a nil arrival is never passed to `Observe` from `/exec`, because nil means "read the clock now".
- Frame and response key order is taken from the object literals at each call site in `src/index.ts`. Audit lines are `audit.Head` plus the spread of the request's fields, then `result`.
- The audit session is carried in the context (`audit.WithSession`) for `/exec` only. The queue replay, the ask and grant hooks and `/notify` log without one, as in TypeScript.
- `approve.sock` is bound under umask 0177 and chmod 0600, before the socket directory is created.
