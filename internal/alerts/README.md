# internal/alerts

Port of `src/alerts.ts`: the alert inbox and the device-code holder.

- An alert is `{id, at, text, peer, read}` with a 10-hex id, `at` from the injected clock, and
  text capped at 4000 UTF-16 units with a trailing `…`. The newest 500 are kept. The file is
  rewritten through `<file>.tmp.<pid>` at mode 0600.
- Rate limit: 20 alerts per caller key and 60 in total per rolling 10 minutes; a refused alert
  is `ok: false` and not stored. The caller key is the verified session id, else `unverified`.
- `Dismiss` marks an alert read; it does not delete it.
- Unreadable lines are skipped when the file loads.
- `DeviceCodes` holds a device code for `TTL` and drops it by a timer. `After` and `Clock` are
  fields, so a test fires the timer by hand instead of sleeping.

## Where it differs from TypeScript (unreachable from a file the broker wrote)

A line that parses to a non-object (`5`, `[]`) is kept and rewritten by TypeScript and dropped
by Go; `null` makes TypeScript throw. `stores.nonobject.alerts` in `known-divergences.txt`.
