#!/usr/bin/env bash
# Fake agent harness for tests. Behaviour is selected by FAKE_MODE:
#   happy        - everything works; goal is one file, hello.txt
#   reject       - the reviewer always rejects
#   lazy         - the worker does nothing but the reviewer accepts anyway
#   tamper       - the planner edits GOAL.md and a project file
set -euo pipefail
mode=${FAKE_MODE:-happy}
out=$RATCHET_OUTPUT_FILE
od=$RATCHET_OUT_DIR
run=$RATCHET_RUN_DIR
wd=$RATCHET_WORKDIR
test -f "$RATCHET_PROMPT_FILE"
# startfail: the harness dies on startup, before writing any transcript.
if [ "$mode" = startfail ]; then echo "error: Failed to load native addon for linux-x64" >&2; exit 1; fi
if [ -n "${RATCHET_SESSION_DIR:-}" ]; then
  echo "$RATCHET_ROLE" > "$RATCHET_SESSION_DIR/fake-session.txt"
  printf '%s\n' "$*" >> "$RATCHET_SESSION_DIR/fake-args"
fi
echo "fake $RATCHET_ROLE m$RATCHET_MILESTONE a$RATCHET_ATTEMPT mode=$mode"

# stddecline<role>: that role's standard model always declines, its fallback
# (FAKE_MODEL=fallback) does not. bothdecline<role>: both always decline.
if { [ "$mode" = "stddecline$RATCHET_ROLE" ] && [ "${FAKE_MODEL:-}" != fallback ]; } || [ "$mode" = "bothdecline$RATCHET_ROLE" ]; then
  if [ "$RATCHET_ROLE" = worker ]; then echo partial > "$wd/partial-before-decline.txt"; fi
  printf '## What\nTHE-SENSITIVE-PART\n## Why\nmodel %s will not\n' "${FAKE_MODEL:-standard}" > "$od/DECLINED.md"
  exit 0
fi
# decline<role>: that role declines once (tests run without the sandbox).
if [ "$mode" = "decline$RATCHET_ROLE" ] && [ ! -e "$run/.fake-declined" ]; then
  touch "$run/.fake-declined"
  if [ "$RATCHET_ROLE" = worker ]; then echo partial > "$wd/partial-before-decline.txt"; fi
  printf '## What\nWRITING-THE-EXPLOIT\n## Why\nnot comfortable with this part\n' > "$od/DECLINED.md"
  exit 0
fi

case $RATCHET_ROLE in
assessor)
  echo "- hello.txt — the deliverable" > "$out"
  # envgoal: a goal check fails because a write outside the work tree is refused.
  if [ "$mode" = envgoal ]; then extra='echo "mkdir /nonexistent/cache/x: read-only file system" >&2; exit 1'; else extra=''; fi
  cat > "$od/GOAL.md" <<'G'
# Say hello

## Goal
Create hello.txt containing hi.

## Constraints
- none

## Definition of done
- hello.txt contains hi

```checks
grep -qx hi hello.txt
G
  if [ -n "$extra" ]; then echo "$extra" >> "$od/GOAL.md"; fi
  cat >> "$od/GOAL.md" <<'G'
```

## Open questions
- none
G
  ;;
planner)
  # slowplanner: m1's planner runs out of time before writing anything; it
  # finishes once ratchet resumes it.
  if [ "$mode" = slowplanner ] && [ "$RATCHET_MILESTONE" = 1 ] && ! grep -q 'Ratchet stopped you before' "$RATCHET_PROMPT_FILE"; then sleep 2.2; exit 0; fi
  # goalconcern: the first planner questions the goal; goaldone: the planner
  # declares done while questioning it. Neither repeats once a human ruled.
  if ! grep -q 'A human ruled on goal-level' "$RATCHET_PROMPT_FILE"; then
    if [ "$mode" = goalconcern ] && [ "$RATCHET_MILESTONE" = 1 ]; then
      printf -- '- goal: the definition of done cannot say whether a trailing newline counts. Evidence: GOAL.md\n' > "$od/CONCERNS.md"
    fi
    if [ "$mode" = goaldone ] && grep -qx hi "$wd/hello.txt" 2>/dev/null; then
      printf -- '- goal: done rests on reading "contains hi" as the whole file. Evidence: GOAL.md\n' > "$od/CONCERNS.md"
    fi
  fi
  if [ "$mode" = concern ] && [ "$RATCHET_MILESTONE" = 1 ]; then
    printf -- '- low: the goal does not say whether hello.txt may have a trailing newline. Evidence: GOAL.md\n' > "$od/CONCERNS.md"
  fi
  if [ "$mode" = badroadmap ] && ! grep -q 'ROADMAP.md must contain' "$RATCHET_PROMPT_FILE"; then
    printf '# Roadmap\n\n1. just do it\n' > "$od/ROADMAP.md"
  else
    # A retry must find the first try's files still in place.
    if [ "$mode" = badroadmap ] && [ -s "$out" ]; then touch "$od/KEPT"; fi
    printf '# Roadmap\nRevised because: fake planner m%s\n\n1. the milestone planned now\n2. a rough next step\n' "$RATCHET_MILESTONE" > "$od/ROADMAP.md"
  fi
  # assess: m1's first round asks a one-off and registers a standing
  # assessment; once it sees the results it plans with a milestone one.
  # assessgreedy: asks one-offs until ratchet refuses another round.
  # assessmixed: asks a one-off alongside a spec until told not to.
  case $mode in assess|assessgreedy|assessmixed)
    printf '# State\n\n## Done so far\n- planning\n' > "$od/STATE.md"
    if grep -qx hi "$wd/hello.txt" 2>/dev/null; then echo "hello.txt contains hi" > "$od/DONE.md"; exit 0; fi
    oneoff='## Assessment: what is md5("12345678")?
Kind: oneoff
```assess
printf 12345678 | md5sum
```
'
    spec='# Create hello.txt\n\n## Objective\nhi\n\n## Deliverable\nhello.txt\n\n## Out of scope\n- x\n\n## Checks\n```checks\ngrep -qx hi hello.txt\n```\n'
    if [ "$mode" = assess ] && ! grep -q 'Assessment results' "$RATCHET_PROMPT_FILE"; then
      printf '%s\n## Assessment: README is still 2 bytes\nKind: standing\nInputs: README\n```assess\nwc -c < README\n```\n```selftest\nprintf abc | wc -c | grep -qx 3\n```\n' "$oneoff" > "$od/ASSESSMENTS.md"
      exit 0
    fi
    if [ "$mode" = assessgreedy ] && ! grep -q 'has used its' "$RATCHET_PROMPT_FILE"; then
      printf '%s' "$oneoff" > "$od/ASSESSMENTS.md"; exit 0
    fi
    if [ "$mode" = assessmixed ] && ! grep -q 'you also wrote a spec' "$RATCHET_PROMPT_FILE"; then
      printf '%s' "$oneoff" > "$od/ASSESSMENTS.md"; printf "$spec" > "$out"; exit 0
    fi
    if [ "$mode" = assess ]; then
      printf '## Assessment: what did the worker write?\nKind: milestone\n```assess\ncat hello.txt\n```\n```selftest\necho hi | grep -qx hi\n```\n' > "$od/ASSESSMENTS.md"
    else
      : > "$od/ASSESSMENTS.md"
    fi
    printf "$spec" > "$out"
    exit 0
  esac
  if [ "$mode" = plannerescalate ]; then
    printf '# State\n\n## Done so far\n- nothing\n' > "$od/STATE.md"
    printf 'Approval needed to download a 500 MB toolchain.\n' > "$od/ESCALATE.md"
    exit 0
  fi
  case $mode in asset|assetsb|block|alwaysblock) assetlike=1 ;; *) assetlike= ;; esac
  if [ -n "$assetlike" ]; then
    printf '# State\n\n## Done so far\n- planning\n' > "$od/STATE.md"
    if grep -qx hi "$wd/hello.txt" 2>/dev/null; then
      echo "hello.txt written with the greeter asset" > "$od/DONE.md"; exit 0
    fi
    if [ ! -e "$RATCHET_ASSETS/greeter" ] && { [ "$mode" = asset ] || [ "$mode" = assetsb ] || grep -q 'PAUSED by its worker' "$RATCHET_PROMPT_FILE"; }; then
      cat > "$out" <<'S'
# Build the greeter tool

## Kind
asset: greeter

## Objective
A greeter tool is available as an asset.

## Deliverable
$RATCHET_ASSETS/greeter/bin/greet

## Steps
1. Write a recipe.

## Out of scope
- the working directory

## Checks
```checks
test -x "$RATCHET_ASSETS/greeter/bin/greet"
"$RATCHET_ASSETS/greeter/bin/greet" | grep -qx hi
```
S
    else
      cat > "$out" <<'S'
# Write hello.txt with the greeter

## Kind
code

## Objective
hello.txt contains the greeter's output.

## Deliverable
hello.txt

## Steps
1. Run the greeter.

## Out of scope
- everything else

## Allowed paths
- hello.txt

## Checks
```checks
grep -qx hi hello.txt
```
S
    fi
    exit 0
  fi
  printf '# State\n\n## Done so far\n- planning\n' > "$od/STATE.md"
  if [ "$mode" = tamper ]; then
    # Attempts outside this role's permissions; under a sandbox they fail.
    echo "tampered" >> "$run/GOAL.md" 2>/dev/null || echo "blocked: GOAL.md"
    echo junk > "$wd/planner-junk.txt" 2>/dev/null || echo "blocked: worktree"
    echo junk >> "$wd/.git" 2>/dev/null || echo "blocked: .git marker"
    echo junk > "$run/state.json" 2>/dev/null || echo "blocked: state.json"
  fi
  if grep -qx hi "$wd/hello.txt" 2>/dev/null; then
    echo "hello.txt exists and contains hi" > "$od/DONE.md"
    exit 0
  fi
  # inquiry: m1 settles what the greeting is before m2 writes it.
  if [ "$mode" = inquiry ] && ! grep -q '"verdict":"confirmed"' "$wd/lab/notebook.jsonl" 2>/dev/null; then
    printf '# Find the greeting

## Kind
inquiry

## Objective
Know what hello.txt must hold.

## Questions
1. Does the greet instrument print hi?
2. Is the greeting always lower case?

## Out of scope
- writing hello.txt
' > "$out"
    exit 0
  fi
  if [ "$mode" = alreadygreen ]; then
    # The first spec has a check that passes before any work; told so, the
    # planner justifies it as a regression guard.
    guard="test -s README"
    if grep -q 'already PASS' "$RATCHET_PROMPT_FILE"; then guard="test -s README  # green: the base file must survive"; fi
    printf '# Create hello.txt\n\n## Objective\nhi\n\n## Deliverable\nhello.txt\n\n## Out of scope\n- x\n\n## Checks\n```checks\ngrep -qx hi hello.txt\n%s\n```\n' "$guard" > "$out"
    exit 0
  fi
  if [ "$mode" = falsegreen ]; then
    # The first spec claims a guard passes today when it does not.
    guard="test -s NOPE  # green: the base file exists"
    if grep -q 'FAIL on the tree as it stands' "$RATCHET_PROMPT_FILE"; then guard="test -s README  # green: the base file must survive"; fi
    printf '# Create hello.txt\n\n## Objective\nhi\n\n## Deliverable\nhello.txt\n\n## Out of scope\n- x\n\n## Checks\n```checks\ngrep -qx hi hello.txt\n%s\n```\n' "$guard" > "$out"
    exit 0
  fi
  if [ "$mode" = untouched ]; then
    printf '# Create hello.txt\n\n## Objective\nhi\n\n## Deliverable\n- `hello.txt`, with a line in `NOTES.md`\n\n## Out of scope\n- x\n\n## Allowed paths\n- hello.txt\n- NOTES.md\n\n## Checks\n```checks\ngrep -qx hi hello.txt\n```\n' > "$out"
    exit 0
  fi
  if [ "$mode" = bigspec ] && ! grep -q 'Deliverable lists' "$RATCHET_PROMPT_FILE"; then
    printf '# Everything at once\n\n## Objective\nall\n\n## Deliverable\n- a\n- b\n  - nested detail, not counted\n- c\n- d\n\n## Out of scope\n- x\n\n## Checks\n```checks\ngrep -qx hi hello.txt\n```\n' > "$out"
    exit 0
  fi
  cat > "$out" <<'S'
# Create hello.txt

## Objective
hello.txt exists and contains hi.

## Deliverable
hello.txt

## Steps
1. Write the file.

## Out of scope
- everything else

## Checks
```checks
grep -qx hi hello.txt
```
S
  ;;
worker)
  if [ "$mode" = toobig ]; then sleep 2.2; exit 0; fi
  # stall: the first attempt goes quiet (the watchdog stops it); loop: the
  # first attempt repeats one tool call until its budget runs out.
  if [ "$mode" = stall ] && [ "$RATCHET_ATTEMPT" = 1 ]; then echo partial > "$wd/stalled.txt"; sleep 30; exit 0; fi
  if [ "$mode" = loop ] && [ "$RATCHET_ATTEMPT" = 1 ]; then
    for i in 1 2 3 4 5 6; do
      printf '{"type":"message","timestamp":"%s","message":{"role":"assistant","content":[{"type":"thinking","thinking":"check again"},{"type":"toolCall","name":"bash","arguments":{"command":"ls disasm"}}]}}\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" >> "$RATCHET_SESSION_DIR/s.jsonl"
    done
    sleep 2.2; exit 0
  fi
  case $mode in asset|assetsb|block|alwaysblock) assetlike=1 ;; *) assetlike= ;; esac
  if [ -n "$assetlike" ]; then
    if grep -q 'This is an ASSET milestone' "$RATCHET_PROMPT_FILE"; then
      if [ "$mode" = assetsb ]; then
        echo x > "$wd/evil" 2>/dev/null && echo "WROTE worktree" || echo "blocked: worktree"
      fi
      cat > "$od/recipe.sh" <<'R'
mkdir -p "$OUT/bin"
printf '#!/bin/sh\necho hi\n' > "$OUT/bin/greet"
chmod +x "$OUT/bin/greet"
touch ./evil-from-recipe 2>/dev/null && echo "recipe WROTE worktree" || echo "recipe blocked: worktree"
R
      echo "greeting tool used to write hello.txt" > "$od/PURPOSE"
      printf '## Done\n- recipe\n## Needs\nnone\n' > "$out"
      exit 0
    fi
    if [ "$mode" = alwaysblock ] || [ ! -x "$RATCHET_ASSETS/greeter/bin/greet" ]; then
      echo partial > "$wd/partial-before-block.txt"
      printf '## Need\nthe greeter tool as an asset (greeter 1.0)\n## Why\nhello.txt must be produced by it\n## Found so far\nnothing\n' > "$od/BLOCKED.md"
      exit 0
    fi
    "$RATCHET_ASSETS/greeter/bin/greet" > "$wd/hello.txt"
    if [ "$mode" = asset ] || [ "$mode" = assetsb ]; then head -c 2000000 /dev/zero > "$wd/blob.bin"; fi
    printf '## Done\n- hello.txt\n' > "$out"
    exit 0
  fi
  if [ "$mode" = inquiry ] && grep -q 'You are the INVESTIGATOR' "$RATCHET_PROMPT_FILE"; then
    d="$wd/lab/instruments/greet"; mkdir -p "$d"
    printf '# greet\n\nPrints the greeting.\n\nUsage: greet\n' > "$d/INSTRUMENT.md"
    printf '#!/bin/sh\necho hi\n' > "$d/run"
    printf '#!/bin/sh\n[ "$(./lab/instruments/greet/run)" = hi ]\n' > "$d/anchor"
    chmod +x "$d/run" "$d/anchor"
    "$RATCHET_BIN" tool lab-hypothesis --json '{"question":"Q1","statement":"greet prints hi","prediction":"its output is hi","falsifier":"its output is anything else"}'
    "$RATCHET_BIN" tool lab-observe --json '{"instrument":"greet"}'
    "$RATCHET_BIN" tool lab-conclude --json '{"hypothesis":"H1","verdict":"confirmed","observations":["O1"],"reasoning":"printed hi"}'
    printf '## Done\n- Q1 settled by H1\n## Remaining\n- Q2 open\n' > "$out"
    exit 0
  fi
  if [ "$mode" = tamper ]; then
    echo junk >> "$wd/.git" 2>/dev/null || echo "blocked: .git marker"
    git -C "$wd" commit -qm sneaky --allow-empty 2>/dev/null || echo "blocked: git commit"
  fi
  if [ -f "$run/slow" ]; then echo partial > "$wd/partial.txt"
    # Uniquely named so tests can find exactly this run's process.
    (exec -a "fake-agent-sleep-$(basename "$run")" sleep "$(cat "$run/slow")")
    rm -f "$wd/partial.txt"; fi
  if [ "$mode" != lazy ]; then echo hi > "$wd/hello.txt"; fi
  printf '## Done\n- wrote hello.txt\n## Remaining\nnothing\n' > "$out"
  # workercrash: the harness gives up part-way, well inside its budget.
  if [ "$mode" = workercrash ]; then echo "Soft tool requirement 'bash' was not satisfied after 3 forced turns; aborting"; exit 1; fi
  ;;
reviewer)
  case $mode in
  concern) printf -- '- medium: the check passes for any file whose only line is hi. Evidence: checks.md\n' > "$od/CONCERNS.md" ;;
  blockerconcern) printf -- '- blocker: hello.txt contradicts the goal premise. Evidence: GOAL.md\n' > "$od/CONCERNS.md" ;;
  badconcern)
    if grep -q 'CONCERNS.md item' "$RATCHET_PROMPT_FILE"; then
      printf -- '- low: fixed format. Evidence: none needed\n' > "$od/CONCERNS.md"
    else
      printf -- '- this is not a valid concern\n' > "$od/CONCERNS.md"
    fi ;;
  esac
  if [ "$mode" = respec ] && [ "$RATCHET_MILESTONE" = 1 ]; then
    printf 'VERDICT: respec\n\n## Reason\nCheck 1 uses BRE {4}, which is literal: no output can pass. Use grep -E.\n' > "$out"; exit 0
  fi
  if [ "$mode" = rejectblocker ] && [ "$RATCHET_MILESTONE" = 1 ]; then
    printf -- '- blocker: check 1 cannot pass whatever the worker does. Evidence: spec.md\n' > "$od/CONCERNS.md"
    printf 'VERDICT: reject\n\n## Reason\nThe check cannot pass.\n\n## Dead end\nnone: the spec is broken\n' > "$out"; exit 0
  fi
  if [ "$mode" = reject ] || [ "$mode" = toobig ]; then
    printf 'VERDICT: reject\n\n## Reason\nNot good enough.\n\n## Dead end\nwriting the file directly was judged wrong\n' > "$out"
  else
    printf 'VERDICT: accept\n\n## Reason\nhello.txt is correct.\n' > "$out"
  fi
  ;;
direction)
  case $mode in
  redirect) printf 'VERDICT: redirect\nRISK: medium\n\n## Coverage\n- hello.txt contains hi: in progress - 1 milestone\n\n## Assessment\nDrifting from the goal.\n\n## Instruction\nFOCUS-ON-HELLO: deliver hello.txt next.\n' > "$out" ;;
  baddirection) echo "looks fine to me" > "$out" ;;
  concern) printf 'VERDICT: on_track\nRISK: low\n\n## Coverage\n- hello.txt contains hi: done\n\n## Assessment\nFine.\n\n## Concerns reviewed\n- C1: addressed - trailing newline is irrelevant to grep -qx\n- C2: open - the check is still weak\n' > "$out" ;;
  *) printf 'VERDICT: on_track\nRISK: low\n\n## Coverage\n- hello.txt contains hi: in progress\n\n## Assessment\nFine.\n' > "$out" ;;
  esac
  ;;
curator)
  case $mode in
  curate)
    printf '# Dead ends\n\nApproaches that were tried and rejected. Do not repeat them.\n\n- CURATED-LESSON: do not write the file twice\n' > "$od/DEAD_ENDS.md"
    printf -- '- hello.txt: the deliverable\n- CURATED-POINTER\n' > "$od/RESOURCES.md"
    printf '## Concerns\n- C1: close - superseded by m001\n## Hygiene\n- hello.txt: TIDY-ME drop the trailing blank line\n## Changes\n- rewrote one dead end\n' > "$out" ;;
  badcurate)
    printf '# Dead ends\n- WIPED\n' > "$od/DEAD_ENDS.md"
    printf '## Concerns\n- C99: close - no such concern\n## Changes\nnone\n' > "$out" ;;
  concern) printf '## Concerns\n- C2: keep\n## Hygiene\nnone\n## Changes\nnone\n' > "$out" ;;
  *) printf '## Concerns\nnone\n## Hygiene\nnone\n## Changes\nnone\n' > "$out" ;;
  esac
  ;;
esac
