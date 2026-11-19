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
echo "fake $RATCHET_ROLE m$RATCHET_MILESTONE a$RATCHET_ATTEMPT mode=$mode"

case $RATCHET_ROLE in
assessor)
  echo "- hello.txt — the deliverable" > "$out"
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
```

## Open questions
- none
G
  ;;
planner)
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
  ;;
reviewer)
  if [ "$mode" = reject ]; then
    printf 'VERDICT: reject\n\n## Reason\nNot good enough.\n\n## Dead end\nwriting the file directly was judged wrong\n' > "$out"
  else
    printf 'VERDICT: accept\n\n## Reason\nhello.txt is correct.\n' > "$out"
  fi
  ;;
esac
