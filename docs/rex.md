# rex

the-broker supports two terminal multiplexers, herdr and rex, and talks to either one through the herdr CLI shape. Under rex, the broker is pointed at `broker-rex`, a herdr-compatible adapter binary (source in `rex/`, a separate Go module named `brokerrex`) that accepts the same argv, prints the same JSON and exits with the same statuses, but talks to a rex server. The broker's validation, argv and audit paths are the same code either way.

The wire and audit field is still called `herdrPane`. It now means "multiplexer pane id": a rex block id such as `block:<uuid>`. Every id shape rex uses (`session:`, `window:`, `block:`) passes the broker's pane pattern, `^[A-Za-z0-9:_.-]{1,64}$` in broker-web and `paneRE` in `internal/session`.

herdr is the default when nothing is set. This page covers setting up rex, switching an existing herdr host to it ("Cutover", "Moving herdr sessions into rex") and what differs between the two.

## What changes, by component

| Component | herdr (default) | rex |
|---|---|---|
| `client/broker-run` | claims `HERDR_PANE_ID` | claims `HERDR_PANE_ID`, else `REX_BLOCK` |
| `broker-approve` (TUI) | needs `HERDR_ENV=1`, `HERDR_BIN_PATH`, `HERDR_PANE_ID` | when `HERDR_ENV` is not `1` and `REX_BLOCK` is set: runs the adapter with pane `$REX_BLOCK`. Adapter is `BROKER_REX_BIN`, else `broker-rex` beside the `broker-approve` executable, else `broker-rex` on `PATH`; the binary and its directory must be owned by root or the current user and not group or world writable, or the candidate counts as missing |
| `broker-web` | `BROKER_WEB_HERDR_BIN` or the mise shim | `BROKER_WEB_MUX=rex`: `BROKER_WEB_REX_BIN`, default `/usr/local/bin/broker-rex`; `BROKER_WEB_HERDR_BIN` is ignored |

If both `HERDR_ENV=1` and `REX_BLOCK` are set, herdr wins in the TUI. `HERDR_ENV=1` with a missing `HERDR_BIN_PATH` or `HERDR_PANE_ID` stays disabled; it never falls back to rex.

## Setup

1. Commit `rex/` and install the adapter as root from a checkout you trust:

   ```bash
   sudo bash deploy/install-broker-rex.sh
   ```

   It builds `rex/` from `HEAD` in a throwaway worktree (as `$SUDO_USER`, not root), installs `/usr/local/bin/broker-rex` root-owned `0755`, keeps a backup of any previous binary and prints the backup directory (the restore command itself is printed only when a post-install check fails). Re-running with no new commit changes nothing. It refuses sources under a group- or world-writable directory. Test it with `./test/install_broker_rex_test.sh`.

2. Adapter config, `~/.config/broker-rex/config.json` (or the file named by `BROKER_REX_CONFIG`). It is optional only while every machine is this box; it is **required** as soon as any other machine is configured, because `--machine agent` resolves through `machines.agent` (an unknown label is refused, and `BROKER_WEB_HERDR_MACHINES=agent` alone is not enough). It is refused if it is group- or world-writable or owned by another user (the adapter exits `config_unsafe`):

   ```json
   {"machines": {"agent": {"ssh": "agent-local", "bin": "/usr/local/bin/broker-rex"}},
    "agent_commands": {"claude": "claude"},
    "shell": "/bin/sh"}
   ```

   - `machines`: label -> ssh target and the absolute path of `broker-rex` on that host. This replaces `herdr machine list`; `machine list --json` prints it in herdr's shape. Labels you list here must also be in `BROKER_WEB_HERDR_MACHINES`. The remote host needs `broker-rex` installed (the same install script, run there) and runnable over `ssh <target>` with no prompt; every remote call is `ssh -T ... <target> -- <bin> rpc-stdin` with the request on stdin.
   - `agent_commands`: kind -> the single-line command typed into the new pane's shell by `agent start`. Without an entry the kind's own name is typed (`claude`, `codex`, ...). A command with a newline is refused.
   - `shell`: the shell new workspaces start (default: rex's own default).

   The adapter finds the rex server from `BROKER_REX_SOCKET`, then a `unix://` `REX_SERVER` (`%20` and the like are decoded), then `$XDG_RUNTIME_DIR/rex/server.sock`, then `/run/user/<uid>/rex/server.sock`. It never starts a server. broker-web runs under systemd with no `XDG_RUNTIME_DIR`, which is fine: it falls through to the uid path. Because of that last step, anything that must not touch your live server (tests, experiments) has to set both `BROKER_REX_SOCKET` and `XDG_RUNTIME_DIR`; `HOME` and `XDG_*` are kept by broker-web's child environment.

3. broker-web, in `~/.config/broker-web/env`:

   ```
   BROKER_WEB_MUX=rex
   ```

   This one line is the whole cutover even if the file already pins `BROKER_WEB_HERDR_BIN` to a herdr shim: with `rex` the binary is `BROKER_WEB_REX_BIN` (default `/usr/local/bin/broker-rex`) and `BROKER_WEB_HERDR_BIN` is ignored, which start-up logs. The other `BROKER_WEB_HERDR_*` variables keep their meaning (machine labels, ssh attach targets, approval machines) for both multiplexers. The adapter's own `BROKER_REX_*` and `REX_SERVER` variables from broker-web's environment are passed through to it, on top of the short allow-list every multiplexer child already gets (`HOME`, `USER`, `LOGNAME`, `PATH`, `LANG`, `TMPDIR`, `HERDR_*`, `XDG_*`, `LC_*`); nothing else of broker-web's environment is.

| Variable | Meaning |
|---|---|
| `BROKER_WEB_MUX` | `herdr` (default) or `rex`. Anything else stops start-up. |
| `BROKER_WEB_REX_BIN` | Only read with `BROKER_WEB_MUX=rex`. Absolute path of the adapter, default `/usr/local/bin/broker-rex`. A relative path stops start-up. |
| `BROKER_WEB_ATTACH_REMOTE_BIN` | The command word run on a remote machine for an attach, after `env COLORTERM=truecolor`. Default `herdr`, or `broker-rex` with `BROKER_WEB_MUX=rex`. Must match `^[A-Za-z0-9_./-]{1,128}$` and not start with `-`, or start-up fails. Set it to an absolute path if `broker-rex` is not on the remote ssh `PATH`. |

4. The approval TUI needs no setting: run `broker-approve` in a rex terminal. It finds the adapter on `PATH` (so `/usr/local/bin/broker-rex`) or via `BROKER_REX_BIN`. A `broker-rex` beside it in the checkout's `bin/` is used only if neither it nor `bin/` is group or world writable, which a `go build` under a `002` umask is not; root-owned `/usr/local/bin` always passes. It takes over Rex.app for a request instead of opening a popup, so `herdr plugin link` is not used. On macOS, where the TUI runs as another user, install with `--rex-user` (`docs/macos-port.md`, "Rex").

## Cutover

1. Install the adapter on this box (above), and on every remote machine you list (`machines.agent` in the config). Create the config (step 2) if any machine other than this one is used.
2. Check it as the broker-web user: `/usr/local/bin/broker-rex --version` answers when the rex server is reachable.
3. Check the list path with the same environment broker-web has: `env -i HOME=$HOME PATH=/usr/bin:/bin /usr/local/bin/broker-rex agent list`. For each remote machine, `env -i HOME=$HOME PATH=/usr/bin:/bin /usr/local/bin/broker-rex --machine agent agent list` must print an `agent_list` too (this is the ssh path broker-web uses; `ssh agent-local /usr/local/bin/broker-rex --version` isolates the remote half).
4. Add the single line `BROKER_WEB_MUX=rex` to the env file and restart `broker-web`. Leave `BROKER_WEB_HERDR_BIN` and the other herdr variables as they are: the binary is now `BROKER_WEB_REX_BIN`, and the start-up log says `BROKER_WEB_HERDR_BIN is ignored`. The log line is `rex` with the binary and version. `rex is not usable` means the adapter cannot reach the server. `BROKER_WEB_MUX=rex but the binary reports a different multiplexer; the Sessions tab is disabled` means `BROKER_WEB_REX_BIN` points at something that is not broker-rex: fix the path.
5. The Settings About row and the attach failure text name `rex`.
6. Run `broker-approve` inside a rex terminal and confirm the pane shows `blocked` while a request waits.

## Moving herdr sessions into rex

`deploy/migrate-herdr-to-rex` moves idle Claude Code sessions from herdr panes into rex blocks. Run it as the account that owns the sessions (`operator` for its own, `agent` for the agent's). The conversation carries over; terminal scrollback does not.

```bash
deploy/migrate-herdr-to-rex                              # print the plan, change nothing
deploy/migrate-herdr-to-rex --run --trust-folder --close # move everything in the plan
deploy/migrate-herdr-to-rex --run --pane w8:pS           # move one pane
```

With `--run` it takes one pane at a time:

1. Reads the Claude session id and directory from `~/.claude/sessions/<pid>.json`. It only reads that file; the running process does not show the id.
2. Checks again that the session is idle, then sends that Claude `SIGTERM` and waits for it to exit (`--exit-wait`, default 30 s). It never sends `SIGKILL`.
3. Creates a rex block and checks that its shell is in the session's directory. The first pane of a herdr workspace becomes a rex session with the workspace's label; later panes of that workspace become more windows in the same session.
4. Starts `claude --resume <id>` in the block through `broker-rex agent start` and confirms `broker-rex agent list` shows the block as a `claude` agent.
5. Records the move in `~/.local/state/broker-rex/herdr-migration.json`.
6. With `--close`, closes the herdr pane. Without it the pane stays open with a shell in it.

### When a move fails

Before step 2 the script prints the command that brings the session back by hand (`cd <dir> && claude --resume <id>`). After step 2 the session runs nowhere until the move is recorded (step 5). Every way out of that stretch ends the same way, including Ctrl-C, a closed terminal and a `kill` of the script: it works out where the session is, and it cannot be interrupted while it does.

- **Claude is listed in the rex block, and still is three seconds later:** it stays there and is recorded. Nothing is typed into herdr.
- **Claude is not in rex:** the script removes the rex terminal it made and types the resume command into the herdr pane. It types only when the pane is at a shell prompt, and it uses the command the session was started with, not `--claude`.
- **It cannot tell, or cannot remove the rex terminal:** it types nothing into herdr and says where to look.

It says "resumed again in herdr" only after it has seen a process with that session id in the pane and that process is still running three seconds later. Otherwise it says what it did and repeats the by-hand command. Then it stops; later panes are not touched. Run it again after fixing the problem: sessions already moved no longer appear in herdr's agent list.

### What it skips

The plan names each skipped pane and the reason:

- A session that herdr or Claude itself reports as anything but idle (`idle` or `done` in herdr, `idle` in the session record).
- A session started with extra arguments. `--allow-args` moves it when every argument is one of a short list of flags (`--model`, `--permission-mode`, `--dangerously-skip-permissions` and a few more; `--help` lists them) and passes them on after `--resume <id>`. A session started with a prompt, `--print`, `--session-id`, `--fork-session` or a subcommand is never moved: resuming with those would do something else.
- A pane where it cannot find exactly one process named `claude` with a session record written by that same process.

### The folder-trust question

Claude Code asks whether it trusts the folder every time it starts in a home directory, and "No, exit" is selected first. A resumed session therefore sits `blocked` until someone selects "Yes, I trust this folder" and presses Enter. `--trust-folder` does that. It presses Enter only after reading the screen and seeing Yes selected, and it answers no other question. The block is in the directory the session was already running in (step 3), so this trusts nothing new.

### Limits

- `--claude` is shell text typed into the rex block as given.
- A second run at the same time is refused. A record file that cannot be read, or does not have the expected shape, stops the run before anything is touched. So do a `rex` and a `broker-rex` that list different sessions.
- "Idle" means Claude is waiting for input. A session can still own background work (a background shell command, a monitor, a loop), and `SIGTERM` ends that work. Check for it before moving a session that may have some.
- Run from inside a rex terminal, the script still addresses the right blocks: every rex command names its session.

Test it with `python3 test/migrate_herdr_to_rex_test.py`: a stub herdr, real processes named `claude`, an isolated rex server, the real adapter and the fake agent.

## Rollback

Remove the `BROKER_WEB_MUX` line and restart `broker-web`: `BROKER_WEB_HERDR_BIN` (still in the env file) is used again and the start-up check expects a binary that does not start with `broker-rex `. Nothing else needs editing; remove `BROKER_WEB_REX_BIN` and `BROKER_WEB_ATTACH_REMOTE_BIN` only if you set them for rex. Run `broker-approve` in herdr again. `broker-run` needs no change. To restore a previous adapter build, install the copy from the backup directory the install script printed: `sudo install -o root -g root -m 0755 <backup dir>/usr_local_bin_broker-rex /usr/local/bin/broker-rex`.

## What differs from herdr

- **Ids.** Panes are rex block ids, workspaces are rex sessions, tabs are rex windows. `herdrPane` in the audit log and approval cards holds the block id.
- **Agent status.** herdr detects agents itself. rex only learns status from programs that report it (OSC 7501), as Claude Code does; the adapter maps rex states to `idle`, `working`, `blocked`, `done` and `unknown`, and lists a terminal as an agent only when its **foreground process** is a known agent kind (Claude Code reports as `claude` even though rex names the binary `2.1.325`) or is `broker-approve`; a status record alone never creates a row, and the kind never comes from the record. Status comes only from records whose owner is that foreground process (pid and name); a record left behind by a process that has exited, or printed by a plain shell, is ignored, and an agent with no record of its own is `unknown`. `agent prompt` refuses a pane whose foreground is not an agent (`not_an_agent`) and never types into `broker-approve`. The agent-kind allow-list for new sessions is unchanged.
- **Agents are recognised by process name.** The foreground process must be a known kind: the native Claude Code binary (argv0 `claude`) is listed, but a Claude installed through npm that runs as `node .../cli.js` is not, unless the script path itself names a known kind. Pane lists, `agent prompt` and `agent start` all use the same rule.
- **`agent start` can say `agent_not_started` for a slow launcher.** If the shell is still the foreground process 2 s after the launch command was typed, the adapter reports `agent_not_started`. An agent started through a slow shell function or wrapper that has not yet forked by then can be misreported; the pane may still start the agent afterwards.
- **Detached blocks are not listed.** `agent list` reads the sessions and windows rex shows; a block that is detached from every window has no foreground process in any view, so it does not appear. herdr listed every pane of its server.
- **Symlinked `--cwd`.** herdr reports the resolved path, so `docs/web-setup.md` tells you to pick the real directory. The adapter reports the path you asked for when it resolves to the shell's actual directory, so a symlinked directory passes the broker's "opened another directory" check under rex. A missing directory still fails it (rex falls back to `$HOME` and the adapter reports that).
- **A request switches Rex.app to the approval TUI.** There is no popup under rex. `agent focus --platform macos` on the TUI's own pane makes every connected Mac app select its session and replies with the apps that agreed; `agent back` asks only those to navigate back, which works across rex servers because the app keeps that history. See `docs/tui.md`. When updating, install the adapter before restarting `broker-approve`: an adapter without `--platform` refuses the switch.
- **Remote focus is a no-op for the app.** `--machine agent agent focus` focuses the block on agent's rex server; a rex app connected only to this box's server is not connected to that server, so it is not asked to switch and the call still succeeds.
- **`pane read` on a full-screen app returns that screen.** For an app on the alternate screen (vim, less) the adapter reads what rex shows for that screen, not the scrollback of the shell underneath.
- **Web terminal.** `broker-web` attaches with `broker-rex agent attach <block> --takeover`, which takes the block's size from the rex app and gives it back when the browser disconnects.
- **Chat tab.** With `BROKER_WEB_MUX=rex`, the agent's chat system prompt names the `rex` CLI (`rex ls`, `rex block ls`, `rex capture`) for finding sibling sessions, in place of the `herdr` commands.

## Adapter reference

`broker-rex <command>` accepts the herdr argv the broker uses and nothing else. A JSON error body (`{"error":{"code":...,"message":...}}`) goes to stderr. Exit status: 0 success, 1 failure, 2 usage (unknown command or bad flags).

| Command | `--machine` | Budget | Used by |
|---|---|---|---|
| `--version` | no | 4 s | broker-web start-up, About row |
| `agent list`, `workspace list` | yes | 2.5 s | broker-web poll, TUI sessions |
| `workspace create` | yes | 12 s | new-session endpoint |
| `agent start` | yes | readiness window plus 10 s | new-session endpoint |
| `agent prompt` | yes | 12 s | new-session endpoint |
| `agent focus` | yes | 2.5 s | TUI sessions, a request taking the screen |
| `ios select` | yes | 8 s | the native app opening a session it started in Rex on the same device |
| `agent back --client ID` | no | 2.5 s | giving the screen back |
| `pane read` | yes | 8 s | history endpoint |
| `pane process-info` | yes | 1.2 s | wheel gate |
| `pane report-agent`, `pane release-agent` | no | 1.8 s | approval TUI, for its own block |
| `machine list` | no | none | TUI sessions |
| `agent attach <block> --takeover` | no (broker-web runs it through ssh itself) | none | web terminal |
| `rpc-stdin` | no | none | the remote half of `--machine` |

`agent list` fails (non-zero, `list_timeout` or the server's error) instead of printing a partial list; only a session or block that vanished mid-listing is skipped. Over `--machine` every wait is the command's budget plus 6 s but never more than its broker caller allows (agent list and workspace list 3 s, process-info 1.5 s, create 15 s, start 75 s, prompt 15 s, read 10 s, focus 3 s) minus 300 ms, the ssh runs in its own process group and dies with the adapter (Linux: the parent-death signal; macOS: a `/bin/sh` watcher that kills the group when the pipe the adapter holds closes without a release). Error codes beyond herdr's: `not_an_agent` (prompt to a non-agent pane), `agent_not_started` (the shell is back at its prompt and the agent never ran: binary missing or crashed at once; not a waiting code), `list_timeout`, `input_failed` (attach could not deliver input).

Environment: `BROKER_REX_SOCKET`, `REX_SERVER`, `XDG_RUNTIME_DIR` (server lookup), `BROKER_REX_CONFIG` (config path) and `REX_BLOCK` (the caller's own block).

## Validation

`test/rex_parity.sh` is the single entry point. It builds the adapter, runs everything below against isolated rex servers (explicit short socket outside `/tmp`, both `BROKER_REX_SOCKET` and `XDG_RUNTIME_DIR` set, isolation proven before anything mutates), prints the matrix, and exits non-zero on any FAIL. It records `rex ls --json` on the default socket before and after and fails if it changed, and fails if any temp directory is left behind. Needs `rex`, `go`, `python3` and `node` (for the web frontend helpers). `REX_PARITY_SHORT=1` skips the 60 s `agent_not_ready` test; `BROKER_REXLIVE_NO_REMOTE=1` skips the optional read-only `ssh agent-local` check; `BROKER_REXLIVE_REX` names a rex binary other than `/usr/bin/rex` to test against.

What each layer proves:

- `rex/`: the adapter's own contract tests against isolated rex servers and a fake agent.
- `web/` and `tui/` with `-tags rexlive`: the broker's own code driving the real `broker-rex` against an isolated rex server (`test/fixtures/fakeagent` stands in for Claude Code). Plain `go test` never needs rex.
- Differential tests: the goldens in `rex/testdata/herdr`, repo fixtures, and read-only live herdr output are fed through the same broker parsers as the adapter's output.
- `test/rex_claim_e2e_test.sh`: `REX_BLOCK` claimed by `broker-run`, through the broker, to the `herdrPane` on the wire.
- The full existing suites with herdr as the default (Go, JS `node --test`, `broker_client_test.py`).

A MANUAL row needs a human or hardware the script cannot reach. It is never counted as PASS.

### Result

Last run of `test/rex_parity.sh` (all rows below are from the real run, 2026-11-15, after the review fix round, adapter built from this branch):

| # | Result | Capability | Where the broker uses it | Proof |
|---|---|---|---|---|
| 1 | PASS | --version probe | web/herdr.go Version; startup check, About row | `TestRexLiveVersionNamesTheAdapterAndFailsWhenTheServerIsGone`, `TestVersionReportsServer`, `TestVersionFailsWhenServerIsUnreachable` |
| 2 | PASS | agent list: fields, title, cwd, state mapping | web/herdr.go List (5s poll), tui/sessions.go | `TestRexLiveListMapsAgentFieldsTitleAndEveryState`, `TestAgentListReportsAgentStatusAndShape`, `TestAggregateStatusPicksTheMostUrgentRecord` |
| 3 | PASS | agent list: agent kinds without native status | web/herdr.go List | `TestRexLiveAnAgentKindWithoutNativeStatusStartsAndListsAsUnknown`, `TestAgentListDetectsAgentByProcessWhenItReportsNoStatus` |
| 4 | PASS | workspace list: id and label | web/herdr.go parseWorkspaceLabels, tui/sessions.go | `TestRexDiffWorkspaceListKeysAndTypesMatchHerdr`, `TestWorkspaceListShape` |
| 5 | PASS | workspace create + real cwd for fallback detection | web/herdrstart.go startSession | `TestRexLiveStartSessionDetectsAMissingDirectory`, `TestRexDiffCreatedPaneParsesToTheSameFieldsAsHerdrsReply`, `TestWorkspaceCreateReportsTheFallbackWhenTheDirectoryIsMissing` |
| 6 | PASS | agent start: label, launch, ready detection | web/herdrstart.go | `TestRexLiveStartSessionCreatesLabelsAndDeliversTheFirstMessageIntact`, `TestAgentStartWaitsForReadinessAndLabelsTheBlock` |
| 7 | PASS | agent start: agent_blocked code | web/herdrstart.go, web/asks.go waitingCode | `TestRexLiveStartSessionReportsABlockedAgentAndAsksTreatItAsWaiting`, `TestAgentStartReportsAgentBlockedWithoutWaitingForTheTimeout` |
| 8 | PASS | agent start: agent_not_ready code (full 60s window) | web/herdrstart.go, web/asks.go waitingCode | `TestRexLiveAgentNotReadyIsReportedWithHerdrsErrorShape`, `TestRexLiveStartSessionWaitsOutTheFullReadyTimeoutThenSaysAgentNotReady`, `TestAgentStartReportsAgentNotReadyOnTimeout` |
| 9 | PASS | agent prompt: multi-line, multi-byte text | web/herdrstart.go, web/newsession.go | `TestRexLiveStartSessionCreatesLabelsAndDeliversTheFirstMessageIntact`, `TestRexLiveNewSessionEndpointStartsTheAgentDeliversThePromptAndExplainsFailures`, `TestAgentPromptDeliversMultiLineTextExactlyThenSubmits` |
| 10 | PASS | agent attach: initial paint, live output, truecolour | web/termrelay.go via startPTY | `TestRexLiveAttachPaintsTheScreenThenStreamsLiveOutputAndTruecolour`, `TestAttachPaintsTheCurrentScreenThenStreamsLiveOutputAndInput` |
| 11 | PASS | agent attach: typed input incl. multi-byte | web/termrelay.go pumpInput | `TestRexLiveAttachTypedInputReachesTheBlockIncludingMultiByteCharacters`, `TestRexLiveTerminalSocketRelaysPaintTypingResizeWheelAndEndsWithTheProgram`, `TestAttachHoldsBackAnIncompleteUTF8Sequence` |
| 12 | PASS | agent attach: resize reaches the block | web/termpty.go Resize | `TestRexLiveAttachResizeReachesTheBlock`, `TestAttachSetsTheBlockSizeAndFollowsResizes` |
| 13 | PASS | agent attach: wheel bytes from parseWheel | web/termrelay.go parseWheel, web/wheelgate.go | `TestRexLiveAttachWheelBytesFromParseWheelFollowTheBlocksMouseMode`, `TestRexLiveAttachWheelIsIgnoredWhenTheBlockHasNoMouseModeSoTheBrowserOwnsScrollback`, `TestAttachTurnsAWheelIntoArrowKeysOnTheAlternateScreen` |
| 14 | PASS | agent attach: exit, SIGHUP/SIGTERM, size handed back | web/termpty.go Stop | `TestRexLiveAttachEndsWhenTheProgramExitsAndWhenThePtyIsStopped`, `TestRexLiveAttachGivesTheBlocksSizeBackOnLeave`, `TestAttachDisownsTheBlockOnSIGHUPAndSIGTERM` |
| 15 | PASS | pane process-info + wheel gate (onlyClaude) | web/wheelgate.go ForegroundNames | `TestRexLiveForegroundNamesReadClaudeEvenWhenRexNamesTheVersionedBinary`, `TestRexLiveForegroundNamesOfAShellFailTheWheelGate`, `TestRexLiveWheelGateClosesWhenTheForegroundStopsBeingClaude`, `TestRexLiveViewTicketsEnableTheWheelOnlyForAClaudeForegroundAndIgnoreTyping`, `TestRexDiffProcessInfoParsesToTheSameNamesAsHerdr` |
| 16 | PASS | pane read: colour, unwrapped, sanitised history | web/history.go PaneHistory + stripEscapes | `TestRexLivePaneHistoryKeepsColoursAndUnwrapsLongLines`, `TestRexLiveHistoryEndpointServesTheAgentsScrollbackWithoutRexEscapes`, `TestPaneReadReturnsUnwrappedColouredLines` |
| 17 | PASS | terminal websocket: ticket, relay, audit, view vs input | web/terminal.go, web/termrelay.go | `TestRexLiveTerminalSocketRelaysPaintTypingResizeWheelAndEndsWithTheProgram`, `TestRexLiveViewTicketsEnableTheWheelOnlyForAClaudeForegroundAndIgnoreTyping` |
| 18 | PASS | new-session endpoint (3 steps, error relay) | web/newsession.go | `TestRexLiveNewSessionEndpointStartsTheAgentDeliversThePromptAndExplainsFailures` |
| 19 | PASS | notify when a pane becomes blocked | web/panes.go | `TestRexLivePanesNotifyWhenAnAgentBecomesBlocked` |
| 20 | PASS | claimed pane resolves to its workspace label | web/panes.go ClaimedWorkspace | `TestRexLiveAClaimedBlockResolvesToItsWorkspaceLabelForTheApprovalCard` |
| 21 | PASS | env: BROKER_REX_* passed through, no live fallback | web/herdr.go env, rexAdapterEnv | `TestRexLiveBrokerWebPassesTheAdapterVariablesThroughItsProcessEnvironment`, `TestSocketResolutionOrder`, `TestTheTestProcessCannotReachTheLiveServerByAccident` |
| 22 | PASS | --machine over ssh (fixed argv, text on stdin) | web/herdr.go argv, rex/remote.go | `TestRemoteRunsTheAdapterOverSSHWithFixedArgvAndMatchesTheLocalResult`, `TestRemoteNeverPutsFreeTextOnTheSSHCommandLine`, `TestRemoteRelaysRemoteErrorsAndExitStatus` |
| 23 | PASS | remote attach argv, broker-rex as the remote word | web/herdr.go AttachCmd | `TestRexLiveRemoteAttachRunsBrokerRexByNameOverSSHWithTheFixedArgv` |
| 24 | PASS | live read-only list of the agent's rex over ssh (optional) | ssh agent-local <adapter> agent list / workspace list | `TestRexLiveAgentsLiveRexListsThroughTheBrokerParsersOverSSH` |
| 25 | PASS | report-agent / release-agent: status on the TUI's own block | tui/herdr.go sync, release | `TestRexLiveSignalFromTheTUIBecomesAProgramStatusOnItsOwnBlock`, `TestTheApprovalTUIReportsBlockedAndIdleThroughTheAdapterWhileItRuns`, `TestReportAgentNeverAppliesAnOlderSequenceNumber` |
| 26 | PASS | agent focus / agent back: a request takes the screen and gives it back | tui/takeover.go | `TestRexLiveFocusEventsReachTheTUI`, `TestAgentBackAsksOnlyTheAppsThatSwitched` |
| 27 | PASS | sessions list incl. machine list --json | tui/sessions.go | `TestRexLiveSessionsListShowsAgentPanesWithWorkspaceLabelAndTitle`, `TestRexLiveSessionsListSkipsAnUnreachableMachineFromTheAdapterConfig`, `TestMachineListMatchesHerdrShape` |
| 28 | PASS | agent focus | tui/sessions.go Focus | `TestRexLiveFocusJumpsToTheAgentsWindowWithoutAnApp`, `TestAgentFocusSelectsTheSessionInAppsAndToleratesRefusal` |
| 29 | PASS | client: REX_BLOCK claimed -> herdrPane on the wire and in audit | client/broker-run, internal/session | `claim-e2e`, `TestRexLiveABlockClaimedThroughREXBLOCKLinksToItsSessionRow`, `python-client`, `daemon` |
| 30 | PASS | differential: TUI parsers on herdr vs broker-rex output | tui parseAgents/parseWorkspaces/parseMachines | `TestRexDiffTUIParsersReadAdapterOutputLikeHerdrOutput`, `TestRexDiffMachineListParsesToTheSameLabelsAsHerdr` |
| 31 | PASS | differential: web parsers on herdr vs broker-rex output | web parsePanes/parseWorkspaceLabels/parseCreatedPane | `TestRexDiffAgentListAndWorkspaceListFeedTheSameBrokerParsersWithTheSameFields` |
| 32 | PASS | differential: error JSON shape and exit status | web/herdrstart.go parseHerdrError | `TestRexDiffErrorsHaveHerdrsShapeAndExitNonZero`, `TestUnknownCommandExitsTwo` |
| 33 | PASS | agent list: stale or spoofed status never lists a pane as an agent | web/panes.go, tui/sessions.go (rows are process-based) | `TestDetectAgent`, `TestAPlainShellPrintingAStatusRecordIsNotListedAsAnAgent`, `TestAnExitedAgentLeavingItsRecordBehindIsNotListedAtTheShellPrompt`, `TestAReportAgentFromAShellDoesNotMakeThePaneAnAgent`, `TestTheApprovalTUIReportsBlockedAndIdleThroughTheAdapterWhileItRuns`, `TestRexLiveSignalFromTheTUIBecomesAProgramStatusOnItsOwnBlock` |
| 34 | PASS | agent prompt: refused in a non-agent pane, nothing is sent | web/herdrstart.go prompt step | `TestAgentPromptRefusesAPaneThatHostsNoAgentAndSendsNothing`, `TestAgentPromptRefusesAPaneWhoseAgentExitedAfterStart`, `TestAgentPromptNeverTypesIntoTheApprovalTUI`, `TestAgentPromptDoesNotPressEnterWhenTheAgentLeavesAfterThePaste` |
| 35 | PASS | agent start: a missing agent binary or an error state is not 'waiting' | web/asks.go waitingCode | `TestAgentStartReportsAMissingAgentBinaryAsNotStartedNotAsWaiting`, `TestAgentStartDoesNotTreatAnErrorStateAsReady` |
| 36 | PASS | agent start/prompt: a dialog at the end of long scrollback is seen | web/asks.go waitingCode | `TestBlockedScreenReasonFindsTheDialogAtTheEndOfAnEscapeHeavyScrollback`, `TestScreenTailReadsTheEndOfALargeScrollback` |
| 37 | PASS | agent list: a partial list is an error, a vanished block is not | web/panes.go (a short list drops panes and re-notifies) | `TestAgentListFailsInsteadOfReturningAPartialListWhenAnythingFails`, `TestAgentListFailsWhenTheBudgetRunsOut`, `TestAgentListIgnoresABlockThatVanishedMidListing`, `TestClientCloseDoesNotWaitOutAPeerThatNeverAnswersTheCloseHandshake` |
| 38 | PASS | agent attach: early resize applied, failed write ends the attach | web/termpty.go Resize, web/termrelay.go pumpInput | `TestAttachAppliesAResizeThatArrivesWhileItIsStillStartingUp`, `TestAttachEndsWithAnErrorInsteadOfDroppingInputWhenAWriteFails`, `TestDataStreamIsClosedWithNormalClosureWhenTheReaderIsCancelled`, `TestDataStreamDoesNotHangWhenTheReaderIsCancelledWhileItReconnects` |
| 39 | PASS | remote calls: no orphaned ssh, every wait inside its caller's timeout | web/herdr.go callers (5s/1.5s/15s/75s), tui/sessions.go (3s) | `TestKillingTheAdapterLeavesNoSSHBehind`, `TestEveryRemoteCommandGivesUpBeforeItsBrokerCallerDoes`, `TestRemoteTimesOutInsideTheCommandBudget` |
| 40 | PASS | a stalled close handshake never keeps a finished command past its deadline | web/wheelgate.go (1.5s), tui/sessions.go (3s) | `TestAProcessWithAStalledCloseHandshakeStillExitsByItsOwnDeadline`, `TestClientCloseDoesNotWaitOutAPeerThatNeverAnswersTheCloseHandshake` |
| 41 | PASS | report-agent: no /tmp state when XDG_RUNTIME_DIR is unset | tui/herdr.go sync | `TestReportAgentWithoutAPrivateRuntimeDirSkipsSequenceOrderingAndNeverUsesTmp`, `TestReportAgentNeverAppliesAnOlderSequenceNumber` |
| 42 | PASS | half-switch refused: BROKER_WEB_MUX=rex uses BROKER_WEB_REX_BIN, startup checks --version | web/config.go, web/serve.go | `TestMuxRexTakesTheAdapterFromRexBinAndKeepsTheOtherHerdrVariablesWorking`, `TestMuxRexIgnoresTheHerdrBinaryTheEnvFileAlreadyPins`, `TestStartupRefusesAHalfSwitchedBinaryInEitherDirection`, `TestStartupLogsWhichHerdrBinaryWasIgnored` |
| 43 | PASS | session-start errors name the active multiplexer | web/herdrstart.go | `TestSessionStartFailuresNameTheActiveMultiplexer` |
| 44 | PASS | TUI runs only an adapter that root or the user owns and others cannot write | tui/herdr.go rexBin | `TestAnAdapterSomeoneElseCouldHaveReplacedIsTreatedAsMissing`, `TestAnAdapterOwnedBySomeoneElseIsTreatedAsMissing`, `TestASymlinkIsJudgedByItsTarget`, `TestALinkInALooseDirectoryToASafeBinaryRunsTheResolvedPathNeverTheLink`, `TestSessionsAreDisabledNotSentToHerdrWhenNoSafeAdapterExists` |
| 45 | PASS | herdr stays the default: web suite | cd web && go vet && go test | `suite-web` |
| 46 | PASS | herdr stays the default: tui suite | cd tui && go vet && go test | `suite-tui` |
| 47 | PASS | herdr stays the default: JS tests | web/jstest/*.test.mjs | `js` |
| 48 | PASS | herdr stays the default: client + daemon | broker_client_test.py, go vet and go test internal/ | `python-client`, `daemon` |
| 49 | PASS | installer for broker-rex and the flyio installer (umask 022) | deploy/install-*.sh | `install-broker-rex`, `install-flyio` |
| 50 | PASS | default suites need no rex (build tag holds) | web/, tui/ | `guard-default-suites-need-no-rex`, `guard-isolation-core` |
| 51 | PASS | isolation: live rex server untouched | rex ls --json on the default socket, before vs after | `live-rex-unchanged` |
| 52 | PASS | isolation: no temp dirs or servers left | /var/tmp/brl* brx* rexclaim* | `no-temp-dirs` |

Manual checks (never counted as PASS):

| # | Result | Capability | What to check |
|---|---|---|---|
| 53 | MANUAL | real iPhone: PWA terminal on a rex block | Open the Sessions tab on the phone, attach to a rex agent block in view and input mode: paint, soft keyboard, paste, pinch/scroll, rotate. Compare with herdr. |
| 54 | MANUAL | Mac app Remote Control setting | With Remote Control ON in the rex Mac app, 'Focus pane' from the TUI/web must switch the app to that session; with it OFF it must still return success. The refusal path is only proven with a fake app. |
| 55 | MANUAL | The agent's live sessions end to end | Install broker-rex on agent, set BROKER_WEB_MUX=rex plus the agent machine, attach to one of the agent's own agent blocks over real ssh. Only read-only listing over ssh was automated. |
| 56 | MANUAL | real Claude Code in a rex block | Start claude in a rex block: agent list must show claude with idle/working/blocked, pane process-info must name it claude, agent start must reach ready past the trust prompt. |
| 57 | MANUAL | codex, gemini and other kinds without OSC 7501 | Their agent_status stays unknown in rex (herdr detects them from the screen). Confirm the sessions list and new-session flow are still usable with real binaries. |
| 58 | MANUAL | broker-web cutover under systemd | Set BROKER_WEB_MUX=rex in ~/.config/broker-web/env, restart broker-web (no XDG_RUNTIME_DIR): About row and attach text name rex, Sessions list is populated. |
| 59 | MANUAL | push notification for a blocked pane on the phone | Make a rex agent block on a prompt: the web push must arrive (the poll-to-notify path is automated, delivery to the phone is not). |

Result: 52 PASS, 0 FAIL, 0 SKIP, 7 MANUAL.

## Known differences from herdr

Each item names the evidence. Nothing here is hidden behind a PASS in the matrix; rows that cannot be automated are MANUAL.

- **Only Claude Code reports a status.** rex learns an agent's state from OSC 7501, which Claude Code emits natively. Every other kind in the allow-list (codex, gemini, ...) lists with `agent_status: "unknown"` for as long as it runs, so the "blocked" push notification and the blocked badge never fire for them. `agent start` for those kinds treats the agent as ready once it is the foreground process, shows no known dialog and has been up 3 s. Evidence: `TestRexLiveAnAgentKindWithoutNativeStatusStartsAndListsAsUnknown`. Real binaries are a MANUAL row.
- **A silent Claude is never "ready".** For `claude`, `agent start` waits for the status report; a Claude that never reports ends with `agent_not_ready` after the broker's 60 s window. Evidence: `TestAgentStartDoesNotTreatASilentClaudeAsReady`, `TestRexLiveStartSessionWaitsOutTheFullReadyTimeoutThenSaysAgentNotReady`.
- **`agent prompt` refuses a blocked agent.** If the agent reports `blocked` (or shows a known trust dialog without reporting), the adapter exits non-zero with `agent_blocked` and sends nothing, so a first message never answers a trust prompt by accident. broker-web already treats `agent_blocked` and `agent_not_ready` as "the agent is running and needs you". Evidence: `TestRexLiveStartSessionReportsABlockedAgentAndAsksTreatItAsWaiting`.
- **Row keys.** herdr's `agent list` rows also carry `revision`, `state_change_seq` and `terminal_id`. The adapter does not emit them; the broker reads none of them. The six keys the broker does read (`agent`, `agent_status`, `pane_id`, `workspace_id`, `terminal_title_stripped`, `cwd`) are present with the same JSON types. Evidence: `TestRexDiffAgentListAndWorkspaceListFeedTheSameBrokerParsersWithTheSameFields` (logs the key sets).
- **States.** rex `error` is reported as `done` in the list, but `agent start` does not treat it as ready (it ends `agent_not_ready` naming the error); a state rex adds later is read as `idle`, as rex's spec says; an agent with no record of its own is `unknown`. Evidence: `TestRexLiveListMapsAgentFieldsTitleAndEveryState`.
- **Colour codes in history.** rex returns SGR colours as palette (`38;5;1`) rather than the `31` the program wrote. They render the same; only the bytes differ. Evidence: `TestRexLivePaneHistoryKeepsColoursAndUnwrapsLongLines`.
- **Remote machines are one ssh per call.** herdr keeps a bridge to a remote machine. The adapter runs `broker-rex rpc-stdin` over a fresh ssh for every list, create, start, prompt, read and focus (about 0.17 s each to `agent-local` here), so a slow link counts against the TUI sessions list's 3 s and the web list's 5 s limits, and a remote needs `broker-rex` installed. The remote attach is the same ssh, `-tt`, with `broker-rex` as the command word. Evidence: `TestRexLiveRemoteAttachRunsBrokerRexByNameOverSSHWithTheFixedArgv`, `TestRexLiveAgentsLiveRexListsThroughTheBrokerParsersOverSSH` (optional, read-only).
- **Remote `agent list` cannot be tested hermetically from the broker.** The adapter calls `/usr/bin/ssh` by absolute path, so the broker-level `--machine` listing is proven with the adapter's own fake-ssh tests and the optional live read-only check, not by pointing the web `Herdr` at a fake ssh.
- **Status reports only for the caller's own block.** `pane report-agent` writes OSC 7501 to `/dev/tty`, so it works for `$REX_BLOCK` and refuses every other pane (`not_own_pane`). The approval TUI only ever reports for itself. Evidence: `TestRexLiveSignalFromTheTUIBecomesAProgramStatusOnItsOwnBlock`.
- **No approval popup under rex.** The TUI takes the app's screen and gives it back. The return needs a key that counted in the TUI after the switch; a request decided elsewhere leaves you there. Evidence: `TestRexLiveAFocusReportNeedsNoApp`, `TestAReportIsNeitherNeededNorEnoughToGoBack`, `TestAgentBackAsksOnlyTheAppsThatSwitched`.
- **Size ownership.** An attach takes the block's size from the browser and gives it back when the attach ends; the rex Mac app gets its own size again. Evidence: `TestRexLiveAttachGivesTheBlocksSizeBackOnLeave`.
- **Wheel.** On the alternate screen without mouse tracking, one wheel notch is one arrow key (only while the program has mode 1007 on); with mouse tracking the wheel is passed to the program; on the primary screen it is ignored and the browser scrolls its own buffer.
- **Prompt into a shell without bracketed paste.** `agent prompt` checks that the pane hosts an agent before pasting and again before Enter, and clears the line if the agent left in between. If the agent exits in that window and the shell underneath has no bracketed paste, a multi-line prompt's newlines run on arrival.
- **The start-up binary check needs an answer.** The half-switch check compares `--version` output. If `--version` fails at start-up (for the adapter: the rex server is down), broker-web only logs that the multiplexer is not usable and the check does not run.
- **Focus.** `agent focus` focuses the block and then asks every connected rex app to select the session. With Remote Control off the app refuses and the adapter still succeeds. Only a fake app is automated; the real app is a MANUAL row.
