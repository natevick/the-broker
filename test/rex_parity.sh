#!/usr/bin/env bash
set -uo pipefail
umask 022
cd "$(dirname "$0")/.." || exit 2
REPO=$PWD
export GOFLAGS=${GOFLAGS:-}

REX=/usr/bin/rex
if [ -n "${BROKER_REXLIVE_REX:-}" ]; then
  REX=$(realpath -e "$BROKER_REXLIVE_REX") || { echo "rex_parity: BROKER_REXLIVE_REX does not exist" >&2; exit 2; }
  export BROKER_REXLIVE_REX=$REX
fi
T=$(mktemp -d /var/tmp/rexparity.XXXXXX)
STEPS="$T/steps.tsv"
: > "$STEPS"

live_ls() { [ -x "$REX" ] && "$REX" --autostart=false ls --json 2>/dev/null || echo "unavailable"; }
leftovers() { ls -d /var/tmp/brl* /var/tmp/brx* /var/tmp/brxd* /tmp/brlagent* "${XDG_CACHE_HOME:-$HOME/.cache}"/rexclaim.* 2>/dev/null | sort; }

LIVE_BEFORE=$(live_ls)
LEFT_BEFORE=$(leftovers)
trap 'rm -rf "$T"' EXIT

record() { printf '%s\t%s\t%s\n' "$1" "$2" "${3:-}" >> "$STEPS"; }
step() {
  local name=$1; shift
  local log="$T/$name.log"
  if "$@" > "$log" 2>&1; then record "step:$name" PASS; else
    record "step:$name" FAIL "see below"
    echo "---- $name failed; last lines:" >&2; tail -n 15 "$log" >&2
  fi
}

summarize() {
  python3 -I - "$1" "$2" >> "$STEPS" <<'PY'
import json, sys
path, tag = sys.argv[1:3]
result, out = {}, {}
pkg_fail = False
for line in open(path, errors="replace"):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    name = e.get("Test")
    if not name:
        if e.get("Action") == "fail":
            pkg_fail = True
        continue
    if e.get("Action") == "output":
        out.setdefault(name, []).append(e.get("Output", ""))
    elif e.get("Action") in ("pass", "fail", "skip"):
        result[name] = e["Action"]
for name, action in result.items():
    if "/" in name:
        continue
    reason = ""
    for l in reversed(out.get(name, [])):
        s = l.strip()
        if "_test.go:" in s:
            reason = s.split("_test.go:", 1)[1].split(": ", 1)[-1][:160]
            break
    print("%s:%s\t%s\t%s" % (tag, name, action.upper(), reason))
PY
}

go_suite() {
  local tag=$1 dir=$2; shift 2
  local json="$T/$tag.json"
  ( cd "$dir" && go vet "$@" ./... && go test -count=1 -json "$@" ./... ) > "$json" 2> "$T/$tag.err"
  local rc=$?
  summarize "$json" "$tag"
  [ "$rc" = 0 ] || { record "suite:$tag" FAIL "go vet/test exited $rc"; echo "---- $tag suite failed:" >&2; grep -h '"Action":"fail"' "$json" | head -n 5 >&2; tail -n 10 "$T/$tag.err" >&2; }
}

echo "rex_parity: building the adapter"
if ( cd rex && go build -o "$T/broker-rex" . ) > "$T/build.log" 2>&1; then record "step:build" PASS; else record "step:build" FAIL "go build failed"; cat "$T/build.log" >&2; fi
export BROKER_REXLIVE_ADAPTER="$T/broker-rex"

SHORT=()
[ -n "${REX_PARITY_SHORT:-}" ] && SHORT=(-short)

if [ -x "$REX" ]; then
  echo "rex_parity: adapter contract tests (isolated rex servers)"
  go_suite rex rex
  echo "rex_parity: web end-to-end through the broker's own code (rexlive)"
  ( cd web && go vet -tags rexlive ./... && go test -count=1 -json -tags rexlive "${SHORT[@]}" -run 'TestRexLive|TestRexDiff' ./... ) > "$T/webl.json" 2> "$T/webl.err"
  rc=$?; summarize "$T/webl.json" webl; [ "$rc" = 0 ] || { record "suite:webl" FAIL "exit $rc"; tail -n 10 "$T/webl.err" >&2; }
  echo "rex_parity: tui end-to-end through the broker's own code (rexlive)"
  ( cd tui && go vet -tags rexlive ./... && go test -count=1 -json -tags rexlive -run 'TestRexLive|TestRexDiff' ./... ) > "$T/tuil.json" 2> "$T/tuil.err"
  rc=$?; summarize "$T/tuil.json" tuil; [ "$rc" = 0 ] || { record "suite:tuil" FAIL "exit $rc"; tail -n 10 "$T/tuil.err" >&2; }
else
  record "suite:rex" SKIP "rex is not installed"
fi

echo "rex_parity: regression suites with herdr as the default"
go_suite web web
go_suite tui tui

js_failed=""
for f in web/jstest/*.test.mjs; do node --test "$f" > "$T/js.log" 2>&1 || js_failed="$js_failed $f"; done
if [ -z "$js_failed" ]; then record "step:js" PASS; else record "step:js" FAIL "$js_failed"; fi

step python-client env BROKER_CLIENT=./client/broker-run python3 test/broker_client_test.py

if [ ! -x node_modules/.bin/tsx ] && command -v aube > /dev/null; then aube ci > "$T/aube.log" 2>&1; fi
if [ -x node_modules/.bin/tsx ]; then
  ts_failed=""
  for f in session_test session_wire_test session_grant_test approval_frame_test alerts_test repeatasks_test paneapproval_test; do
    [ -e "test/$f.ts" ] || continue # not in the public copy
    node_modules/.bin/tsx "test/$f.ts" > "$T/ts.log" 2>&1 || ts_failed="$ts_failed $f"
  done
  if [ -z "$ts_failed" ]; then record "step:ts" PASS; else record "step:ts" FAIL "$ts_failed"; fi
  step typecheck node_modules/.bin/tsc --noEmit
else
  record "step:ts" SKIP "tsx is not installed (run aube ci in this checkout)"
  record "step:typecheck" SKIP "tsc is not installed"
fi

step install-broker-rex ./test/install_broker_rex_test.sh
step migrate-herdr-to-rex python3 -B test/migrate_herdr_to_rex_test.py
if [ -e test/install_flyio_test.sh ]; then step install-flyio bash -c 'umask 022; ./test/install_flyio_test.sh'; else record "step:install-flyio" SKIP "not in this copy"; fi
if [ -x node_modules/.bin/tsx ]; then step claim-e2e ./test/rex_claim_e2e_test.sh; else record "step:claim-e2e" SKIP "tsx is not installed"; fi
step guard-isolation-core cmp web/rexlive_isolation_test.go tui/rexlive_isolation_test.go
step guard-default-suites-need-no-rex bash -c '! (cd web && go test -list "RexLive|RexDiff" .) | grep -q "^TestRex" && ! (cd tui && go test -list "RexLive|RexDiff" .) | grep -q "^TestRex"'

LIVE_AFTER=$(live_ls)
LEFT_AFTER=$(leftovers)
if [ "$LIVE_BEFORE" = "$LIVE_AFTER" ]; then record "step:live-rex-unchanged" PASS; else record "step:live-rex-unchanged" FAIL "rex ls on the default socket changed"; fi
if [ "$LEFT_BEFORE" = "$LEFT_AFTER" ]; then record "step:no-temp-dirs" PASS; else record "step:no-temp-dirs" FAIL "left behind: $(diff <(echo "$LEFT_BEFORE") <(echo "$LEFT_AFTER") | tr '\n' ' ')"; fi

python3 -I - "$STEPS" <<'PY'
import sys

rows = [
    ("--version probe", "web/herdr.go Version; startup check, About row",
     ["webl:TestRexLiveVersionNamesTheAdapterAndFailsWhenTheServerIsGone", "rex:TestVersionReportsServer", "rex:TestVersionFailsWhenServerIsUnreachable"]),
    ("agent list: fields, title, cwd, state mapping", "web/herdr.go List (5s poll), tui/sessions.go",
     ["webl:TestRexLiveListMapsAgentFieldsTitleAndEveryState", "rex:TestAgentListReportsAgentStatusAndShape", "rex:TestAggregateStatusPicksTheMostUrgentRecord"]),
    ("agent list: agent kinds without native status", "web/herdr.go List",
     ["webl:TestRexLiveAnAgentKindWithoutNativeStatusStartsAndListsAsUnknown", "rex:TestAgentListDetectsAgentByProcessWhenItReportsNoStatus"]),
    ("workspace list: id and label", "web/herdr.go parseWorkspaceLabels, tui/sessions.go",
     ["webl:TestRexDiffWorkspaceListKeysAndTypesMatchHerdr", "rex:TestWorkspaceListShape"]),
    ("workspace create + real cwd for fallback detection", "web/herdrstart.go startSession",
     ["webl:TestRexLiveStartSessionDetectsAMissingDirectory", "webl:TestRexDiffCreatedPaneParsesToTheSameFieldsAsHerdrsReply", "rex:TestWorkspaceCreateReportsTheFallbackWhenTheDirectoryIsMissing"]),
    ("agent start: label, launch, ready detection", "web/herdrstart.go",
     ["webl:TestRexLiveStartSessionCreatesLabelsAndDeliversTheFirstMessageIntact", "rex:TestAgentStartWaitsForReadinessAndLabelsTheBlock"]),
    ("agent start: agent_blocked code", "web/herdrstart.go, web/asks.go waitingCode",
     ["webl:TestRexLiveStartSessionReportsABlockedAgentAndAsksTreatItAsWaiting", "rex:TestAgentStartReportsAgentBlockedWithoutWaitingForTheTimeout"]),
    ("agent start: agent_not_ready code (full 60s window)", "web/herdrstart.go, web/asks.go waitingCode",
     ["webl:TestRexLiveAgentNotReadyIsReportedWithHerdrsErrorShape", "webl:TestRexLiveStartSessionWaitsOutTheFullReadyTimeoutThenSaysAgentNotReady", "rex:TestAgentStartReportsAgentNotReadyOnTimeout"]),
    ("agent prompt: multi-line, multi-byte text", "web/herdrstart.go, web/newsession.go",
     ["webl:TestRexLiveStartSessionCreatesLabelsAndDeliversTheFirstMessageIntact", "webl:TestRexLiveNewSessionEndpointStartsTheAgentDeliversThePromptAndExplainsFailures", "rex:TestAgentPromptDeliversMultiLineTextExactlyThenSubmits"]),
    ("agent prompt: a message to an existing session, refused for a shell or a blocked agent", "web/sessionprompt.go handlePromptSession",
     ["webl:TestRexLivePromptSessionEndpointDeliversToARunningAgentAndRefusesAShellOrABlockedAgent", "rex:TestAgentPromptRefusesAPaneThatHostsNoAgentAndSendsNothing", "rex:TestAgentPromptRefusesABlockedAgentAndSendsNothing"]),
    ("agent attach: initial paint, live output, truecolour", "web/termrelay.go via startPTY",
     ["webl:TestRexLiveAttachPaintsTheScreenThenStreamsLiveOutputAndTruecolour", "rex:TestAttachPaintsTheCurrentScreenThenStreamsLiveOutputAndInput"]),
    ("agent attach: typed input incl. multi-byte", "web/termrelay.go pumpInput",
     ["webl:TestRexLiveAttachTypedInputReachesTheBlockIncludingMultiByteCharacters", "webl:TestRexLiveTerminalSocketRelaysPaintTypingResizeWheelAndEndsWithTheProgram", "rex:TestAttachHoldsBackAnIncompleteUTF8Sequence"]),
    ("agent attach: resize reaches the block", "web/termpty.go Resize",
     ["webl:TestRexLiveAttachResizeReachesTheBlock", "rex:TestAttachSetsTheBlockSizeAndFollowsResizes"]),
    ("agent attach: wheel bytes from parseWheel", "web/termrelay.go parseWheel, web/wheelgate.go",
     ["webl:TestRexLiveAttachWheelBytesFromParseWheelFollowTheBlocksMouseMode", "webl:TestRexLiveAttachWheelIsIgnoredWhenTheBlockHasNoMouseModeSoTheBrowserOwnsScrollback", "rex:TestAttachTurnsAWheelIntoArrowKeysOnTheAlternateScreen"]),
    ("agent attach: exit, SIGHUP/SIGTERM, size handed back", "web/termpty.go Stop",
     ["webl:TestRexLiveAttachEndsWhenTheProgramExitsAndWhenThePtyIsStopped", "webl:TestRexLiveAttachGivesTheBlocksSizeBackOnLeave", "rex:TestAttachDisownsTheBlockOnSIGHUPAndSIGTERM"]),
    ("pane process-info + wheel gate (onlyClaude)", "web/wheelgate.go ForegroundNames",
     ["webl:TestRexLiveForegroundNamesReadClaudeEvenWhenRexNamesTheVersionedBinary", "webl:TestRexLiveForegroundNamesOfAShellFailTheWheelGate", "webl:TestRexLiveWheelGateClosesWhenTheForegroundStopsBeingClaude", "webl:TestRexLiveViewTicketsEnableTheWheelOnlyForAClaudeForegroundAndIgnoreTyping", "webl:TestRexDiffProcessInfoParsesToTheSameNamesAsHerdr"]),
    ("pane read: colour, unwrapped, sanitised history", "web/history.go PaneHistory + stripEscapes",
     ["webl:TestRexLivePaneHistoryKeepsColoursAndUnwrapsLongLines", "webl:TestRexLiveHistoryEndpointServesTheAgentsScrollbackWithoutRexEscapes", "rex:TestPaneReadReturnsUnwrappedColouredLines"]),
    ("terminal websocket: ticket, relay, audit, view vs input", "web/terminal.go, web/termrelay.go",
     ["webl:TestRexLiveTerminalSocketRelaysPaintTypingResizeWheelAndEndsWithTheProgram", "webl:TestRexLiveViewTicketsEnableTheWheelOnlyForAClaudeForegroundAndIgnoreTyping"]),
    ("new-session endpoint (3 steps, error relay)", "web/newsession.go",
     ["webl:TestRexLiveNewSessionEndpointStartsTheAgentDeliversThePromptAndExplainsFailures"]),
    ("notify when a pane becomes blocked", "web/panes.go",
     ["webl:TestRexLivePanesNotifyWhenAnAgentBecomesBlocked"]),
    ("claimed pane resolves to its workspace label", "web/panes.go ClaimedWorkspace",
     ["webl:TestRexLiveAClaimedBlockResolvesToItsWorkspaceLabelForTheApprovalCard"]),
    ("env: BROKER_REX_* passed through, no live fallback", "web/herdr.go env, rexAdapterEnv",
     ["webl:TestRexLiveBrokerWebPassesTheAdapterVariablesThroughItsProcessEnvironment", "rex:TestSocketResolutionOrder", "rex:TestTheTestProcessCannotReachTheLiveServerByAccident"]),
    ("--machine over ssh (fixed argv, text on stdin)", "web/herdr.go argv, rex/remote.go",
     ["rex:TestRemoteRunsTheAdapterOverSSHWithFixedArgvAndMatchesTheLocalResult", "rex:TestRemoteNeverPutsFreeTextOnTheSSHCommandLine", "rex:TestRemoteRelaysRemoteErrorsAndExitStatus"]),
    ("remote attach argv, broker-rex as the remote word", "web/herdr.go AttachCmd",
     ["webl:TestRexLiveRemoteAttachRunsBrokerRexByNameOverSSHWithTheFixedArgv"]),
    ("live read-only list of the agent's rex over ssh (optional)", "ssh agent-local <adapter> agent list / workspace list",
     ["webl:TestRexLiveAgentsLiveRexListsThroughTheBrokerParsersOverSSH"]),
    ("report-agent / release-agent: status on the TUI's own block", "tui/herdr.go sync, release",
     ["tuil:TestRexLiveSignalFromTheTUIBecomesAProgramStatusOnItsOwnBlock", "rex:TestTheApprovalTUIReportsBlockedAndIdleThroughTheAdapterWhileItRuns", "rex:TestReportAgentNeverAppliesAnOlderSequenceNumber"]),
    ("agent focus / agent back: a request takes the screen and gives it back", "tui/takeover.go",
     ["tuil:TestRexLiveFocusEventsReachTheTUI", "rex:TestAgentBackAsksOnlyTheAppsThatSwitched"]),
    ("sessions list incl. machine list --json", "tui/sessions.go",
     ["tuil:TestRexLiveSessionsListShowsAgentPanesWithWorkspaceLabelAndTitle", "tuil:TestRexLiveSessionsListSkipsAnUnreachableMachineFromTheAdapterConfig", "rex:TestMachineListMatchesHerdrShape"]),
    ("agent focus", "tui/sessions.go Focus",
     ["tuil:TestRexLiveFocusJumpsToTheAgentsWindowWithoutAnApp", "rex:TestAgentFocusSelectsTheSessionInAppsAndToleratesRefusal"]),
    ("client: REX_BLOCK claimed -> herdrPane on the wire and in audit", "client/broker-run, src/session.ts",
     ["step:claim-e2e", "tuil:TestRexLiveABlockClaimedThroughREXBLOCKLinksToItsSessionRow", "step:python-client", "step:ts"]),
    ("differential: TUI parsers on herdr vs broker-rex output", "tui parseAgents/parseWorkspaces/parseMachines",
     ["tuil:TestRexDiffTUIParsersReadAdapterOutputLikeHerdrOutput", "tuil:TestRexDiffMachineListParsesToTheSameLabelsAsHerdr"]),
    ("differential: web parsers on herdr vs broker-rex output", "web parsePanes/parseWorkspaceLabels/parseCreatedPane",
     ["webl:TestRexDiffAgentListAndWorkspaceListFeedTheSameBrokerParsersWithTheSameFields"]),
    ("differential: error JSON shape and exit status", "web/herdrstart.go parseHerdrError",
     ["webl:TestRexDiffErrorsHaveHerdrsShapeAndExitNonZero", "rex:TestUnknownCommandExitsTwo"]),
    ("agent list: stale or spoofed status never lists a pane as an agent", "web/panes.go, tui/sessions.go (rows are process-based)",
     ["rex:TestDetectAgent", "rex:TestAPlainShellPrintingAStatusRecordIsNotListedAsAnAgent", "rex:TestAnExitedAgentLeavingItsRecordBehindIsNotListedAtTheShellPrompt", "rex:TestAReportAgentFromAShellDoesNotMakeThePaneAnAgent", "rex:TestTheApprovalTUIReportsBlockedAndIdleThroughTheAdapterWhileItRuns", "tuil:TestRexLiveSignalFromTheTUIBecomesAProgramStatusOnItsOwnBlock"]),
    ("agent prompt: refused in a non-agent pane, nothing is sent", "web/herdrstart.go prompt step",
     ["rex:TestAgentPromptRefusesAPaneThatHostsNoAgentAndSendsNothing", "rex:TestAgentPromptRefusesAPaneWhoseAgentExitedAfterStart", "rex:TestAgentPromptNeverTypesIntoTheApprovalTUI", "rex:TestAgentPromptDoesNotPressEnterWhenTheAgentLeavesAfterThePaste"]),
    ("agent start: a missing agent binary or an error state is not 'waiting'", "web/asks.go waitingCode",
     ["rex:TestAgentStartReportsAMissingAgentBinaryAsNotStartedNotAsWaiting", "rex:TestAgentStartDoesNotTreatAnErrorStateAsReady"]),
    ("agent start/prompt: a dialog at the end of long scrollback is seen", "web/asks.go waitingCode",
     ["rex:TestBlockedScreenReasonFindsTheDialogAtTheEndOfAnEscapeHeavyScrollback", "rex:TestScreenTailReadsTheEndOfALargeScrollback"]),
    ("agent list: a partial list is an error, a vanished block is not", "web/panes.go (a short list drops panes and re-notifies)",
     ["rex:TestAgentListFailsInsteadOfReturningAPartialListWhenAnythingFails", "rex:TestAgentListFailsWhenTheBudgetRunsOut", "rex:TestAgentListIgnoresABlockThatVanishedMidListing", "rex:TestClientCloseDoesNotWaitOutAPeerThatNeverAnswersTheCloseHandshake"]),
    ("agent attach: early resize applied, failed write ends the attach", "web/termpty.go Resize, web/termrelay.go pumpInput",
     ["rex:TestAttachAppliesAResizeThatArrivesWhileItIsStillStartingUp", "rex:TestAttachEndsWithAnErrorInsteadOfDroppingInputWhenAWriteFails", "rex:TestDataStreamIsClosedWithNormalClosureWhenTheReaderIsCancelled", "rex:TestDataStreamDoesNotHangWhenTheReaderIsCancelledWhileItReconnects"]),
    ("remote calls: no orphaned ssh, every wait inside its caller's timeout", "web/herdr.go callers (5s/1.5s/15s/75s), tui/sessions.go (3s)",
     ["rex:TestKillingTheAdapterLeavesNoSSHBehind", "rex:TestEveryRemoteCommandGivesUpBeforeItsBrokerCallerDoes", "rex:TestRemoteTimesOutInsideTheCommandBudget"]),
    ("a stalled close handshake never keeps a finished command past its deadline", "web/wheelgate.go (1.5s), tui/sessions.go (3s)",
     ["rex:TestAProcessWithAStalledCloseHandshakeStillExitsByItsOwnDeadline", "rex:TestClientCloseDoesNotWaitOutAPeerThatNeverAnswersTheCloseHandshake"]),
    ("report-agent: no /tmp state when XDG_RUNTIME_DIR is unset", "tui/herdr.go sync",
     ["rex:TestReportAgentWithoutAPrivateRuntimeDirSkipsSequenceOrderingAndNeverUsesTmp", "rex:TestReportAgentNeverAppliesAnOlderSequenceNumber"]),
    ("half-switch refused: BROKER_WEB_MUX=rex uses BROKER_WEB_REX_BIN, startup checks --version", "web/config.go, web/serve.go",
     ["web:TestMuxRexTakesTheAdapterFromRexBinAndKeepsTheOtherHerdrVariablesWorking", "web:TestMuxRexIgnoresTheHerdrBinaryTheEnvFileAlreadyPins", "web:TestStartupRefusesAHalfSwitchedBinaryInEitherDirection", "web:TestStartupLogsWhichHerdrBinaryWasIgnored"]),
    ("session-start errors name the active multiplexer", "web/herdrstart.go",
     ["web:TestSessionStartFailuresNameTheActiveMultiplexer"]),
    ("TUI runs only an adapter that root or the user owns and others cannot write", "tui/herdr.go rexBin",
     ["tui:TestAnAdapterSomeoneElseCouldHaveReplacedIsTreatedAsMissing", "tui:TestAnAdapterOwnedBySomeoneElseIsTreatedAsMissing", "tui:TestASymlinkIsJudgedByItsTarget", "tui:TestALinkInALooseDirectoryToASafeBinaryRunsTheResolvedPathNeverTheLink", "tui:TestSessionsAreDisabledNotSentToHerdrWhenNoSafeAdapterExists"]),
    ("herdr stays the default: web suite", "cd web && go vet && go test", ["step:suite-web"]),
    ("herdr stays the default: tui suite", "cd tui && go vet && go test", ["step:suite-tui"]),
    ("herdr stays the default: JS tests", "web/jstest/*.test.mjs", ["step:js"]),
    ("herdr stays the default: client + TS + typecheck", "broker_client_test.py, tsx tests, tsc", ["step:python-client", "step:ts", "step:typecheck"]),
    ("installer for broker-rex and the flyio installer (umask 022)", "deploy/install-*.sh", ["step:install-broker-rex", "step:install-flyio"]),
    ("herdr sessions move into rex blocks and resume there", "deploy/migrate-herdr-to-rex", ["step:migrate-herdr-to-rex"]),
    ("default suites need no rex (build tag holds)", "web/, tui/", ["step:guard-default-suites-need-no-rex", "step:guard-isolation-core"]),
    ("isolation: live rex server untouched", "rex ls --json on the default socket, before vs after", ["step:live-rex-unchanged"]),
    ("isolation: no temp dirs or servers left", "/var/tmp/brl* brx* rexclaim*", ["step:no-temp-dirs"]),
]

manual = [
    ("real iPhone: PWA terminal on a rex block", "Open the Sessions tab on the phone, attach to a rex agent block in view and input mode: paint, soft keyboard, paste, pinch/scroll, rotate. Compare with herdr."),
    ("Mac app Remote Control setting", "With Remote Control ON in the rex Mac app, 'Focus pane' from the TUI/web must switch the app to that session; with it OFF it must still return success. The refusal path is only proven with a fake app."),
    ("The agent's live sessions end to end", "Install broker-rex on agent, set BROKER_WEB_MUX=rex plus the agent machine, attach to one of the agent's own agent blocks over real ssh. Only read-only listing over ssh was automated."),
    ("real Claude Code in a rex block", "Start claude in a rex block: agent list must show claude with idle/working/blocked, pane process-info must name it claude, agent start must reach ready past the trust prompt."),
    ("codex, gemini and other kinds without OSC 7501", "Their agent_status stays unknown in rex (herdr detects them from the screen). Confirm the sessions list and new-session flow are still usable with real binaries."),
    ("broker-web cutover under systemd", "Set BROKER_WEB_MUX=rex in ~/.config/broker-web/env, restart broker-web (no XDG_RUNTIME_DIR): About row and attach text name rex, Sessions list is populated."),
    ("push notification for a blocked pane on the phone", "Make a rex agent block on a prompt: the web push must arrive (the poll-to-notify path is automated, delivery to the phone is not)."),
]

data = {}
for line in open(sys.argv[1]):
    parts = line.rstrip("\n").split("\t")
    if len(parts) >= 2:
        data[parts[0]] = (parts[1], parts[2] if len(parts) > 2 else "")
data["step:suite-web"] = data.pop("suite:web", ("PASS", ""))
data["step:suite-tui"] = data.pop("suite:tui", ("PASS", ""))

def verdict(refs):
    states, notes = [], []
    for r in refs:
        key = r
        got = data.get(key)
        if got is None:
            states.append("FAIL"); notes.append("did not run: " + r.split(":", 1)[1][:60]); continue
        states.append(got[0])
        if got[0] != "PASS" and got[1]:
            notes.append(got[1])
    if "FAIL" in states:
        return "FAIL", "; ".join(n for n in notes)[:150]
    if all(s == "SKIP" for s in states):
        return "SKIP", "; ".join(notes)[:150]
    skipped = states.count("SKIP")
    return "PASS", ("%d of %d skipped: %s" % (skipped, len(states), "; ".join(notes)[:110]) if skipped else "")

counts = {"PASS": 0, "FAIL": 0, "SKIP": 0, "MANUAL": 0}
import textwrap
WIDTH = 118
IND = " " * 13

def field(label, text):
    lines = textwrap.wrap(text, WIDTH - len(IND) - 12) or [""]
    out = [IND + ("%-11s " % label) + lines[0]]
    out += [IND + " " * 12 + l for l in lines[1:]]
    return out

print()
print("=" * WIDTH)
for i, (cap, where, refs) in enumerate(rows, 1):
    result, note = verdict(refs)
    counts[result] += 1
    names = [r.split(":", 1)[1] for r in refs]
    print("%-3d %-7s %s" % (i, result, cap))
    for l in field("used by", where) + field("proven by", ", ".join(names)):
        print(l)
    if note:
        for l in field("note", note):
            print(l)
for j, (cap, check) in enumerate(manual, len(rows) + 1):
    counts["MANUAL"] += 1
    print("%-3d %-7s %s" % (j, "MANUAL", cap))
    for l in field("to verify", check):
        print(l)
print("=" * WIDTH)
extra = [k for k, v in data.items() if v[0] == "FAIL" and not any(k in refs for _, _, refs in rows)]
for k in extra:
    counts["FAIL"] += 1
    print("FAIL     %s  [%s]" % (k, data[k][1]))
print("RESULT: %d PASS, %d FAIL, %d SKIP, %d MANUAL (a MANUAL row is never a PASS)" % (counts["PASS"], counts["FAIL"], counts["SKIP"], counts["MANUAL"]))
sys.exit(1 if counts["FAIL"] else 0)
PY
