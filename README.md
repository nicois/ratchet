# ratchet

Drive a goal forward in small, verified milestones, with weaker models in mind.
Every role (assessor, planner, worker, reviewer) is a **fresh agent harness
process**. All progress lives on disk and in git, never in an agent's context.
Accepted work is committed as a "notch"; rejected work is discarded, so progress
only moves forward.

```
init ─► assess ─► [human confirms GOAL.md] ─► plan ─► work ─► check ─► review
                                                ▲                        │
                                                │   accept: squash-commit notch
                                                ├── reject: reset to notch, record dead end, retry/replan
                                                └── continue: fresh worker + handoff (max 1)
planner writes DONE.md ─► ratchet runs the goal checks ─► complete
```

## Install

```
go install github.com/nicois/ratchet/cmd/ratchet@latest   # or: go build -o bin/ratchet ./cmd/ratchet
```

## Use

```
cd my-repo                                  # clean working tree required (or --allow-dirty)
ratchet init --goal "Add CSV export to the report command"
$EDITOR <run dir>/GOAL.md                   # check the assessor's definition of done
ratchet confirm
ratchet run                                 # or: ratchet run --detach && ratchet wait
ratchet status [--json]
```

Add `-v`/`--verbose` to `init`, `run` or `step` to see each harness command
(shell-quoted, copy-pasteable), the agent's output live with a `[role]` prefix,
and check results. Output always goes to `<run dir>/logs/` as well.

Inside a git repository ratchet creates a branch `ratchet/<slug>-<id>` and a
worktree at `../<repo>.ratchet/<slug>-<id>`, so your checkout is never touched.
When it finishes, `status` prints the branch, the notch commits and the commands
to review them. Outside git, `--skip-git-check` is required: files are edited in
place and **rejected work is not rolled back**.

Run state lives in `<git-common-dir>/ratchet/runs/<id>/` (never committed;
visible from every worktree), or `./.ratchet/runs/<id>/` outside git:

| File | Owner | Purpose |
|---|---|---|
| `GOAL.md` | human (locked after confirm) | goal, constraints, definition of done + ```checks |
| `RESOURCES.md` | assessor | pointer index of relevant files/commands |
| `STATE.md` | planner (rewritten, line-capped) | current understanding |
| `DEAD_ENDS.md` | ratchet (append-only) | rejected approaches, one line each |
| `ledger.jsonl` | ratchet (append-only) | every event |
| `milestones/NNN/spec.md` | planner | objective, deliverable, out of scope, ```checks |
| `milestones/NNN/attempt-K/` | worker/ratchet/reviewer | `HANDOFF.md`, `checks.md`, `diff.patch`, `review.md`, prompts |
| `logs/` | ratchet | harness output per role invocation |

## Guarantees ratchet enforces (not just asks for)

- **Checks are run by ratchet**, not reported by agents. A reviewer `accept` with
  failing checks is overridden to `reject`.
- **Read-only roles stay read-only**: edits by the planner/reviewer to the work
  tree are discarded; edits to the locked `GOAL.md` by any role are reverted.
- **Output formats are validated**; an invalid output is retried once with the
  exact validation error, then the run escalates.
- **Bounded loops**: `max_rejections` per milestone, then it is abandoned and
  re-planned; `max_consecutive_abandon` abandoned milestones escalate to a human.
- **Timeboxes**: each role's `max_time` is passed to the harness and enforced by
  killing the process group after `kill_grace`.

## Signals and stopping

- First SIGINT/SIGTERM: the running agent session **finishes**, its result is
  recorded, and ratchet stops before the next phase (exit 3).
- Second signal: the agent is killed and the partial phase is **rolled back**
  (work tree reset to HEAD, partial outputs removed); it reruns next time.
- `ratchet stop [--now]` does the same for a detached run.
- After a crash or SIGKILL, phases are idempotent on entry, and the agent gets
  a parent-death signal.

`ratchet run` always continues from a consistent state.

## Exit codes

`0` complete/ok · `1` error · `2` needs a human (confirm, escalated, aborted) ·
`3` limit reached or stopped (run again to continue).

## Configuration

Loaded in order, later overriding earlier, field by field:
built-in defaults → `$XDG_CONFIG_HOME/ratchet/config.yaml` (default `~/.config/ratchet/config.yaml`)
→ `<repo>/.ratchet.yaml` → `--config FILE`. Inspect with `ratchet config`.

```yaml
harness:
  # argv template used for every role. Elements are Go text/templates over:
  #   .Role .Workdir .RunDir .PromptFile .OutputFile .MaxTimeSeconds .Milestone .Attempt
  # The element "{{.ExtraArgs}}" expands to the role's extra_args.
  # The same values are exported as RATCHET_ROLE, RATCHET_WORKDIR, RATCHET_RUN_DIR, ...
  command: [omp, -p, --no-session, --no-title, --cwd, "{{.Workdir}}", --add-dir, "{{.RunDir}}",
            --max-time, "{{.MaxTimeSeconds}}", --auto-approve, "{{.ExtraArgs}}", "@{{.PromptFile}}"]
  env: {}
  env_unset: [CLAUDECODE, CLAUDE_CODE_ENTRYPOINT]

roles:                       # assessor | planner | worker | reviewer
  worker:
    extra_args: [--model, qwen3-coder, --thinking, low]
    max_time: 30m
  reviewer:
    extra_args: [--model, sonnet]
    # command: [...]         # replaces harness.command for this role only

limits:
  max_iterations: 20         # planning rounds per `ratchet run`
  max_rejections: 2
  max_continuations: 1
  max_consecutive_abandon: 2
  max_state_lines: 80
  check_timeout: 10m
  kill_grace: 2m

# prompts_dir: ~/ratchet-prompts   # <role>.md overrides the built-in prompt
# worktree_root: ~/worktrees
```

**Safety:** without a sandbox, agents run with your user's permissions
(`--auto-approve`). The worktree isolates git history, not the filesystem.
Container isolation is planned.
