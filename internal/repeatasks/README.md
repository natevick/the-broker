# internal/repeatasks

Port of `src/repeatasks.ts`: "which asks does the human keep answering", for the approval
pane's repeat-asks view. It reads the audit log, groups human decisions by command shape and
ranks the groups.

- A line counts only when it holds a human decision phrase (`by the operator`, `No response within
  timeout`, `APPROVED once`), is inside the window, and has a usable action. The window is
  1-30 days (`Days`, default 7). The cheap substring test runs before `JSON.parse`, as in
  TypeScript, so a 100 MB log is not parsed line by line.
- `Shape` is the Allow Always token shape when the policy has one, else the command and its
  first two positional words, cut at 200 units. `ClampArgv` bounds what is kept per group.
- Each group is shown with `autoNow` (would the read classifier allow it now) and `grantable`
  (would `grantRefusal` allow a grant for it), asked of the policy and classifier passed in.
- `path.basename` of the tool keeps a lone surrogate, as Node does; Bun replaces it with U+FFFD.
  Production runs Node, and the corpus keeps lone surrogates out of the audit lines it reads. Only a
  hand-written audit line reaches it.
- `test/repeatasks_test.ts` loads the live policy and is private; its recorded calls are in
  `test/diff/corpus/stores-recorded-private.jsonl.gz`, which is excluded from the public copy.
  The public cases are `stores.repeat.*` in `stores-generated.jsonl`, built from the public
  policy fixture.
