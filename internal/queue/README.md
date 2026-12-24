# internal/queue

Port of `src/queue.ts`: the approval queue for autonomous writes.

- One JSON line per entry, newline-terminated, written to `<file>.tmp.<pid>` at mode 0600 and
  renamed over the file. Entries are `*jscompat.Object`, so a record keeps its key order and any
  key this port does not know when it is rewritten. The queue keeps order across a restart
  because the file is the only state.
- An entry is pending while `Date.parse(queuedAt) > now - TTL`, so one exactly a TTL old has
  expired. Expiry runs on `Add`, `List` and `Get` (not `Remove`) and from the daemon's timer, and
  the `OnExpired` hook runs once per entry, after the lock is released.
- A duplicate is an entry with the same command, args, cwd, profile, awsProfile, credentials
  (sorted by UTF-16 order) and write-file as a pending one; the existing entry is returned.
  The queue holds 25.
- A file with any unreadable line reads as an empty queue (all or nothing), as in TypeScript.
- `ParseDate` reads ISO forms only (see `jscompat/dates.go`). The broker only ever writes
  `toISOString()`, so a legacy format is unreachable; a foreign line reads as an invalid date
  and expires.

## Where it differs from TypeScript (all unreachable from a file the broker wrote)

- A line that is valid JSON but not an object (`5`): TypeScript keeps it and later puts the raw
  value in the expiry hook; Go gives the hook an empty object. A `null` line makes TypeScript
  throw. `stores.nonobject.queue` in `known-divergences.txt`.
- No file lock is taken in either; Go adds a mutex per store for goroutine safety.
