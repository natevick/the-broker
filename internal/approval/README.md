# internal/approval

Port of the pure helpers in `src/approval.ts`: `AllowAlwaysRefusedMessage`, `OffersAllowAlways`,
`AnnotateAllowAlways` and `DecisionFor`. `QueueControl` needs the T8 queue and is not ported, and
`Request.Session` is `any` until T9. No regex.
