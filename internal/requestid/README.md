# internal/requestid

Port of `src/requestid.ts`. `New(seed)` starts a counter at the broker's start time in
milliseconds, so a restart never reuses an id from an earlier run; `Next()` increments and
returns, and `Issued()` is the count handed out this run (what `/status` reports as
`requestCount`).

- A seed that is negative or above 2^53-1 is refused (`ErrSeed`); running past 2^53-1 is
  `ErrExhausted`, not a wrap, so an id stays an exact JSON number.
- One mutex guards the counter, so concurrent handlers never share an id. TypeScript is
  single-threaded and needs none.
- The differential function `requestIds` covers the seed matrix, including the edges at
  2^53-1, against `RequestIds`.
