# internal/modes

Port of `src/modes.ts`: `normal`, `bypass` and `lockdown`.

- A bypass carries an expiry (now plus its length). `Current` and `Status` return `normal`
  once the clock is past it, and clear the stored expiry, so an expired bypass is never
  reported, never extended and never survives a read. This is the "a mode expiry returns to
  normal" invariant; the instant of expiry itself still reads as bypass.
- `Lockdown` has no expiry and stays until `Revert`.
- `OnEnterLockdown` hooks run after the manager's lock is released, so a hook may read the
  mode (the queue and ask stores do). A hook that panics is logged and the next one still
  runs; TypeScript catches the thrown error the same way.
- The clock is a field, so tests move time without sleeping. The differential function
  `modeScript` drives the same script through `ModeManager` (with `Date.now` patched) and
  this package.
