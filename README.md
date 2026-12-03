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
ratchet refine                              # optional: settle its open questions with an agent, one at a time
ratchet confirm
ratchet run                                 # or: ratchet run --detach && ratchet wait
ratchet status [--json]                     # what is running now, recent events, roadmap
ratchet log [--json] [--event rejected,blocked] [--milestone N] [--full]
ratchet consult                             # interactive, read-only: explain the run and what to run next
```

`status` shows the phase, the live agent (role, how long it has run, when it
will be stopped, its log), the last 12 ledger events, the advisory roadmap,
assets and accepted notches. `--json` gives the same for agents. `log` is the
whole event history (`ledger.jsonl`): every plan, attempt, check result,
verdict, block and escalation, filterable; `--json` emits one object per line.
`run`, `status` and `log` show each event as a short headline (counts, times,
what happens next, and the start of the reason for a rejection or escalation);
`log --full` and `--json` add the whole detail.

Add `sandbox: {mode: bwrap}` to your config to confine agents (see below).

Add `-v`/`--verbose` to `init`, `run` or `step` to see each harness command
(shell-quoted, copy-pasteable), the agent's output live with a `[role]` prefix,
and check results. Output always goes to `<run dir>/logs/` as well.

Inside a git repository ratchet creates a branch `ratchet/<slug>-<id>` and a
worktree at `../<repo>.ratchet/<slug>-<id>`, so your checkout is never touched.
When it finishes, `status` prints the branch, the notch commits and the commands
to review them.

Whenever the run ends or hands back to a human (complete or escalated), ratchet
writes a **round-up** to `ROUNDUP.md` and commits it as the branch's last commit.
That commit is empty: it changes no files and only carries the message. It
states the goal and the definition of done, then one of two things:

- on completion: the planner's account of how each item is met (`DONE.md`) and
  the result of every goal check ratchet re-ran;
- on escalation: why the run stopped, the planner's `STATE.md`, and the
  commands to continue.

Both kinds also list the open concerns, every milestone's outcome and the
review commands. They end with the `Ratchet-Run:` and
`Ratchet-Outcome: complete|escalated` trailers.

So `git log` alone tells a reviewer what the branch is for and whether it got
there. An escalation while an unaccepted candidate is on HEAD (e.g. a check
runner failing) writes `ROUNDUP.md` but does not commit it, so unreviewed work
never enters the history. Iteration and wall-clock limits are not hand-backs:
`ratchet run` simply continues.

Outside git, `--skip-git-check` is required: files are edited in
place and **rejected work is not rolled back**.

Run state lives in `<git-common-dir>/ratchet/runs/<id>/` (never committed;
visible from every worktree), or `./.ratchet/runs/<id>/` outside git:

| File | Owner | Purpose |
|---|---|---|
| `GOAL.md` | human (locked after confirm; amend while stopped, then resume) | goal, constraints, definition of done + ```checks |
| `RESOURCES.md` | assessor; the curator keeps it current | pointer index of relevant files/commands |
| `STATE.md` | planner (rewritten, line-capped) | established facts only |
| `ROADMAP.md` | planner (rewritten, ≤ 8 steps) | advisory guess at the next steps; must say why it was revised or kept; planners only |
| `DEAD_ENDS.md` | ratchet appends; the curator rewrites | lessons from rejected approaches, one line each |
| `ledger.jsonl` | ratchet (append-only) | every event |
| `ROUNDUP.md` | ratchet | the latest round-up (goal, outcome, evidence or why it stopped); also the branch's last commit |
| `milestones/NNN/spec.md` | planner | objective, deliverable, out of scope, ```checks |
| `milestones/NNN/attempt-K/` | worker/ratchet/reviewer | `HANDOFF.md`, `checks.md`, `diff.patch`, `review.md`, prompts |
| `out/<m>-<a>-<role>/` | the role | the only run-state directory a role writes; ratchet validates it, then copies results into place |
| `logs/` | ratchet | harness output per role invocation |
| `curation/NNN/` | ratchet | each curation pass: the curator's report and the files as they were before it |
| `consult/` | ratchet | the briefings `ratchet consult` gave |
| `refine/` | ratchet | each `ratchet refine` session's briefing, its draft goal and the GOAL.md it replaced (`GOAL.before.md`) |
| `amendments/` | ratchet | each locked goal a human replaced by editing GOAL.md before `ratchet resume` (`<stamp>-GOAL.before.md`) |
| `declined/` | ratchet | each `DECLINED.md` an agent wrote |
| `tools/` | ratchet | the harness tool definitions it writes (`ratchet-validate.ts`, `ratchet-lab.ts`) |
| `sessions/<m>-<a>-<role>/` | the harness | the agent's own transcript (`omp --session-dir`), for humans diagnosing what it did. Under bwrap, agents cannot read other agents' transcripts: they get only the handoff documents |

## Blocked workers and planner escalation

A worker that discovers it needs something outside its milestone - a tool or
dataset that would have to be kept (an asset), an asset that does not work
as-is, a prerequisite outside its `## Allowed paths`, a human decision, or a
spec aimed at the wrong target (an address that holds data not code, a wrong
file format, a value stated as fact that proves different) - does not work
around it, and does not redesign the milestone itself. It writes `BLOCKED.md` (need, why, what it found) and
exits. This is a normal outcome, not a failure: the attempt's changes are
discarded, no dead end or rejection is recorded, and the next planner is told
the need and the paused spec. It meets the need first (usually an asset
milestone), then re-plans the paused work.

If only a human can meet a need (approval for a large download, credentials,
installing software outside the sandbox), the planner writes `ESCALATE.md` and
ratchet stops (exit 2) with that text; `ratchet resume --note "..."` continues.

A reviewer that finds the **spec** defective rather than the work (a check
no correct output could pass, a premise the evidence contradicts) returns
`VERDICT: respec`. The attempt is discarded and the milestone goes straight
back to the planner with the reviewer's diagnosis, instead of being retried
as-is. No dead end is recorded (the approach did not fail). A respec counts
towards `max_consecutive_abandon`, so a planner that keeps writing broken
specs still reaches a human.

## Declining

Every role is told that if it is unwilling to do all or part of its task, or
conflicted about it, it should say so rather than do a reduced or weakened
version: it writes `DECLINED.md` (`## What` it will not do, `## Why`) and
stops. A quietly watered-down result is worse than a clear refusal.

A decline is respected and never worked around. Ratchet:
- records no dead end or rejection;
- discards a declining worker's changes;
- keeps the file in `<run>/declined/` and logs a `declined` event;
- **always stops the run for a human**, whatever the risk threshold.

Re-planning automatically would cut the work into smaller pieces until some
agent complied. The human decides whether the work is in scope. `ratchet resume --note
"..."` re-plans, and the planner is told about the refusal and must not
re-plan the declined work in another form unless the note says it is in scope.
A narrower goal needs a new run. A refusal is never sent back as a format
error.

### A fallback model

Optionally, configure a fallback model, and a decline goes to it instead of
to a human. The **same task** is re-submitted, unchanged: same milestone,
attempt and prompt, never reworded or split. The fallback model is just as
free to decline; if it does, the run stops as above, and both refusals are
kept. Each switch is logged (`declined`, then `fallback`), and work the
fallback model did is marked `model=fallback` in its `worked` event.

**How long it stays on the fallback model:** only the role that declined
switches. It keeps the fallback model through the end of the current
milestone, then tries its standard model again. A refusal is usually quick,
so probing again is cheap. If the standard model declines again, the hold
doubles each time (1, 2, 4, ... milestones, capped at
`limits.fallback_hold_max`, default 8). The first task the standard model
completes without declining ends the streak (`fallback-ended`). `ratchet
status` shows any role currently on its fallback model.

```yaml
harness:
  fallback:                  # used by every role unless the role sets its own
    extra_args: [--model, other-model]   # replaces the role's extra_args
    # command: [...]         # or replace the whole command (if the model is named in harness.command)
    # env: {...}
roles:
  reviewer:
    fallback: {extra_args: [--model, another]}
```

Legitimate work that models are cautious about (security research on your own
systems, analysing firmware you own) goes better when the agents know the
context. The assessor records what you stated about ownership, authorization
and purpose in an optional `## Context` section of GOAL.md, which every role
reads; it never invents any. Review it before `ratchet confirm`.

The reviewer is also told to reject work that quietly leaves out or weakens
part of the spec while presenting itself as complete.

## Before confirming: `ratchet refine`

The assessor lists what it could not decide under `## Open questions`, each
with a default. Answering them by editing GOAL.md works, but a one-line answer
often leaves an agent guessing ("handle errors properly": which, and how will
a check tell?). `ratchet refine` starts an interactive session that works
through them with you, one at a time: why each matters (grounded in the
project), a few concrete options with the default marked, and a follow-up
when an answer is vague, contradicts another ruling or the code, or cannot be
checked. New questions your answers raise are added to the list. Each
confirmed ruling goes straight into the section it belongs to (constraints,
definition of done and its checks, context) and leaves the open questions.

The session edits a draft copy (`refine/<stamp>/GOAL.md`); it cannot write
anything else under the sandbox. When it ends, even early, ratchet validates
the draft as it does the assessor's goal and makes it GOAL.md, keeping the
previous version as `GOAL.before.md`. An invalid draft, or a GOAL.md you
edited by hand meanwhile, is not applied: ratchet says where the draft is.
It then lists any questions still open; run it again or `ratchet confirm`.
It holds the run's lock, so the goal cannot be confirmed mid-session, and it
is refused once the goal is confirmed. `roles.refine` sets its model (a
strong one pays off here), tools and env; `--print` shows the briefing and
command instead.

## When the run stops: `ratchet consult`

`ratchet consult` starts the harness interactively with a briefing: the
status, the full escalation reason, the files that matter for the milestone in
flight, and what each operator command would do *in the current state* (e.g.
whether a plain `resume` would re-plan or retry the same spec). Its first
reply is a diagnosis, whether a human is really needed, and up to three
options with the exact commands to run; then you can question it. It works
on a live run too, and takes no lock.

The session is read-only: under bwrap the run and the worktree are mounted
read-only (it can still run `ratchet status`, `git log` or a check), and it
may read agents' transcripts, which roles cannot. Without the sandbox its
default tools exclude the shell. The command is `harness.interactive_command`,
or by default `harness.command` minus `-p`/`--print` and `--max-time`;
`roles.consult` sets its tools, `extra_args` (a stronger model) and env. The
same command is used for `ratchet refine`.
`ratchet consult --print` shows the briefing path and command instead.

`ratchet resume` with no `--phase` continues where the run stopped, except
after a reviewer's blocking concern on a rejected attempt: retrying that spec
would repeat the problem, so it re-plans (`--phase work` overrides). When a
resume re-plans, the planner is told which milestone was superseded and why.
`ratchet status` shows which phase a plain resume would continue in.

**Amending the locked goal.** To fix the goal once it is confirmed (a typo in
a check, a check the environment cannot run), edit `GOAL.md` while the run is
stopped, then `ratchet resume`. Resume validates the edited goal as it does a
fresh one, makes it the locked goal, keeps the version it replaces under
`amendments/`, logs a `goal-amended` event and tells the next planner which
lines changed. An edit that does not validate is refused and the run stays
stopped. Edit only while stopped: whenever GOAL.md differs from the locked goal
after a role's turn, ratchet restores the locked copy, so an edit made while
the run is going is undone.

## Direction reviews: stepping back with fresh eyes

Each milestone is reviewed against its own spec, but a run can still drift:
several milestones chasing one lead, the deliverable the goal asks for pushed
ever later. Every `direction_every` planning rounds (default 5), before
planning, a **direction** agent reviews the run from a distance. It gets the
goal and its definition of done, STATE.md, the roadmap, one line per
milestone (title, outcome, attempts, time spent) and a file-level summary of
what has been delivered. It does not get notes, logs or transcripts, because
the detail is what it guards against.

It writes `DIRECTION.md`:
- `VERDICT: on_track | redirect`;
- the **risk** of carrying on without a human (`low | medium | high | blocker`);
- the coverage of each definition-of-done item;
- an assessment;
- for a redirect, one instruction for the next planner. The planner's roadmap
  must say how it responded.

**Ratchet, not the agent, decides whether to stop.** It escalates only when
the rated risk reaches the run's threshold (`limits.direction_escalate_at`,
default `blocker`). Below that, the review is recorded and shown in
`ratchet status` and `ratchet log --event direction`, and the run carries on,
so a run whose operator is asleep keeps going at the cost of, at worst, a
wasted milestone. While the run is live:

```
ratchet threshold [low|medium|high|blocker|never]   # show/change when reviews stop this run
ratchet step-back                                   # review before the next planning round
```

### Concerns

Reviewers and planners may also flag risks their normal output cannot
express, in an optional `CONCERNS.md` (at most 2, each with a level and an
`Evidence:`). Examples are an accept whose checks are weak, a result resting
on an unverified assumption, or a definition-of-done item that cannot be
checked. Each becomes an open concern in `<run>/concerns.json`:

- it is shown in `ratchet status`, logged as a `concern` event, and listed to
  later planners;
- a **low** concern (a nit) also carries a disposition — `fix-now` (a
  mechanical defect in a persistent artifact), `fix-if-touched`, or
  `note-only` (the default). Ratchet never fixes a nit itself; the planner
  reads the disposition and decides: `fix-now` nits are folded into a milestone
  that touches the file or batched into one small fixup milestone, `note-only`
  nits are left flagged. This keeps mechanical defects from calcifying into
  precedents while judgement-call nits do not generate churn;
- it stays open until a direction review rules it `addressed` or the curator
  closes it;
- the same threshold applies, so a concern at or above it stops the run. This
  happens after the step's own verdict is applied, so resuming carries on
  from there.

A **goal-level** concern (`- goal: …`) questions the goal itself: a
definition-of-done item that cannot be met or checked as written, evidence
that contradicts the goal's premise, or an ambiguity that changes what "done"
means. It is always recorded as a blocker, because only a human can settle it:

- the run stops as soon as it is raised;
- a planner that declares the goal met while one is open does not complete:
  the run stops for a human instead, even though the goal checks pass;
- `ratchet resume --note "<ruling>"` is the ruling. It closes the goal
  concerns that caused the stop, with the note as the reason, and tells the
  next planner to plan by that reading and not to raise the issue again.

A threshold of `never` still disables all of this.

The planner's `ESCALATE.md`, for needs that stop it planning at all, is
unchanged.

A review that fails or produces unusable output is logged (`direction-failed`)
and planning continues. Reviews are kept in `<run>/direction/NNN.md`. The role
runs rarely, so it is a good place for a stronger model (`roles.direction.extra_args`).

## Curation: keeping the shared files accurate

Every agent reads `DEAD_ENDS.md`, `RESOURCES.md` and the open concerns before
it starts, so a stale entry misleads every later step: a "dead end" that was
really a broken check, a resources index pointing at a superseded file, a
concern about a milestone long since replaced. After each direction review
(and on `ratchet curate`), a **curator** agent, with the same read-only tools,
tidies them:

- rewrites the dead ends as lessons, removing or marking `(superseded by
  mNNN)` entries whose failure was the spec's or whose approach later
  succeeded, and merging duplicates;
- fixes and extends the resources index;
- closes concerns that no longer apply, giving the reason (it cannot change a
  concern's level);
- names up to 3 clean-ups the deliverables need (it cannot edit them: they
  change only through reviewed milestones). The next planner is shown these.
  It folds them into its milestone or puts them on the roadmap.

Before applying a pass, ratchet saves the previous files in
`<run>/curation/NNN/`, and logs a `curated` event with what changed. An
unusable pass changes nothing and is logged (`curate-failed`). Set
`limits.curate: false` to turn it off.

## Assessments: observations the planner commissions

The planner cannot run anything, by design: a role that cannot run tools
cannot drift into doing a worker's job. But a planner that has to recall a
hash, count bytes in a slice or work out an offset gets them wrong, and a
milestone built on a wrong fact is a milestone wasted. So the planner
**commissions** observations and never makes them itself. It writes the
question and a command to `ASSESSMENTS.md`; ratchet runs the command with the
checks' runner, from the working directory, which is read-only. The output is
captured and recorded:

```
## Assessment: what is md5("12345678")?
Kind: oneoff
```assess
printf 12345678 | md5sum
```
```selftest
printf '' | md5sum | grep -q d41d8cd98f00b204e9800998ecf8427e
```
```

- **oneoff**: a question to settle *before* committing. The planner writes it
  instead of a spec; ratchet runs it and calls the planner again, for the same
  milestone, with the answer (each round counts toward `max_iterations`). `limits.assessment_rounds` (default 2; -1 for
  none) caps the rounds one milestone may spend on this. After that the
  planner must plan with what is established.
- **standing**: re-run before each milestone's first planning round until
  cancelled. This is CI for the planning loop: an invariant the plan relies on,
  or a regression guard. A failing or changed result is shown to the planner,
  and stops nothing by itself; if it puts the goal at risk, the planner raises
  a concern, and the usual threshold decides. The standing assessments share
  `limits.assessment_budget` (default 5m) per round, and each command is also
  bounded by `check_timeout`. At most 5 are active.
- **milestone**: attached to the spec being written. Ratchet runs it on each
  attempt's handed-back tree after the checks, and shows the next planner the
  result, even if the attempt is rejected and its tree discarded
  (`milestones/NNN/attempt-K/assessments.md`).

A probe can be as buggy as a guess. Each one may carry a `selftest`: the same
method run on a case whose answer is already known. Standing and milestone
assessments require one. A one-off without one is shown as UNVETTED, and one
whose selftest fails as SELFTEST FAILED. A probe that writes is refused by the
sandbox; without the sandbox, in a git run, its writes are discarded and it is
marked TAINTED. An assessment goes **stale** when the goal changes, or when a
file it lists under `Inputs:` (one whose exact content it assumes, such as a
binary it reads offsets from) changes. A stale standing assessment stops
running, and the planner is told to commission a corrected one.

Assessments are not checks. A check gates acceptance; an assessment informs
the next plan and may have no verdict at all. Their output never reaches the
milestone reviewer. One-offs close once a plan has been committed after them;
milestone ones close when the next milestone is planned. The registry is
`<run>/assessments.json`, and every run, whole, is appended to
`<run>/assessments.log.md`. A human can use them too:

```sh
ratchet assess                          # live assessments and their latest output (--all, --json)
ratchet assess add --kind standing --selftest 'printf abc | wc -c | grep -qx 3' \
    --input fw.bin -- 'stat -c %s fw.bin'
ratchet assess run [A3 ...]             # run now (default: pending one-offs and standing ones)
ratchet assess run --print A3           # show the sandboxed command instead
ratchet assess cancel A3 --note "obsolete since m007"
```

## The lab: settling facts by measuring them

Weak models do arithmetic in their heads and explore with throwaway scripts.
In one 29-attempt run, about one hex sum in six written in their reasoning was
wrong, and several rejections came down to a hand-computed value. The lab
gives every role a place to compute and measure instead, and gives the worker a
discipline for turning a belief into an established fact.

It lives in the working directory under `lab/`, so accepted work keeps it (it
is committed with the milestone) and rejected work loses it:

| Path | Purpose |
|---|---|
| `lab/instruments/<name>/INSTRUMENT.md` | what the instrument measures (first paragraph) and a `Usage:` line |
| `lab/instruments/<name>/run` | executable, any language: measures and prints, changes nothing |
| `lab/instruments/<name>/anchor` | executable: exits 0 only if `run` is right on independently known cases |
| `lab/instruments/<name>/*.go` | instead of `run`: a Go main package in the lab module, built by ratchet; its `_test.go` files are the anchor (`go test`) |
| `lab/go.mod`, `lab/lib/` | a Go lab's module, and helpers shared by instruments (`import "lab/lib"`) |
| `lab/notebook.jsonl` | append-only: hypotheses, observations, conclusions (written only by the tools) |
| `lab/observations/O<n>.txt` | each recorded observation's output (up to 64 KiB; the notebook hashes all of it) |

**One language per lab.** Instruments only stop being rewritten if they can
share helpers in `lab/lib`, and that needs a single language. The assessor
proposes it in a `## Lab` section of GOAL.md, which you confirm with the rest
of the goal:

```
## Lab
Language: go
No project code to call; the firmware files are parsed with the standard library.
```

Its rule: the project's own language when instruments must call the project's
code (C# with the Unity Test Framework in a Unity project, TypeScript in a
Node app); otherwise the language of a library the work depends on, if one
dominates (Python with capstone for disassembly); otherwise
`lab.preferred_language` (default `go`). Workers are told to write instruments
in that language, reviewers to check it, and `lab_catalog` shows it. A goal
without the section still works: workers keep to whatever language the
existing instruments use. Ratchet runs any executable `run`, so the choice is
a convention, not a restriction. Go gets native support: an instrument may be
a Go main package with no `run` script, which `lab_observe` builds (`go build`
in `lab/`; a build error is reported as such) and anchors with `go test`. Its
recorded hash covers `lab/lib`, `go.mod` and `go.sum` too, because they change
what it does.

The tools, as agents see them:

| Tool | Roles | What it does |
|---|---|---|
| `calc` | all dispatched roles | exact arithmetic with Python syntax and precedence, hex and decimal output; `align`, `bits`, `sext`, `bswap32`, ... It runs nothing and reads no files. |
| `lab_catalog` | all dispatched roles (an asset-milestone worker gets only `calc`) | the instruments, and the hypotheses with their verdicts |
| `lab_observe` | worker, reviewer | runs an instrument (its anchor first). A worker's observation is recorded as `O<n>`; a reviewer's is not. |
| `lab_hypothesis` | worker | records a statement, its prediction and its falsifier before testing (in an inquiry, also the question it addresses); returns `H<n>` |
| `lab_conclude` | worker | confirmed / falsified / inconclusive, citing observations |

The tools enforce the rules a prompt can only ask for:

- a hypothesis needs a falsifier different from its prediction;
- a conclusion may cite only observations recorded *after* its hypothesis
  (predict, then measure);
- an observation from an instrument whose anchor failed cannot confirm or
  falsify anything;
- a concluded hypothesis is final: revising it means stating a new one.

Each observation records the instrument's content hash and the output's hash,
so it can be re-run and compared later. `lab/` never raises an "outside the
Allowed paths" flag. Planners may cite a concluded hypothesis as `H<n>`, as
they cite assessments as `A<n>`. Reviewers are told to check that new anchors
can actually fail, that conclusions follow from the cited outputs, and that
the notebook was not edited by hand.

The tools are an omp extension ratchet writes to
`<run dir>/tools/ratchet-lab.ts` and loads with `-e` (`harness.lab_tools`).
Each one runs `ratchet tool <name> --json PARAMS`, which you can also run
yourself, e.g. `ratchet tool calc --json '{"expressions": "0x98000 - 0x1CC"}'`.

## Inquiry milestones: finding things out before delivering

Besides `code` and `asset`, a planner can choose a third milestone kind,
`inquiry`. It settles 1 to 3 questions by measurement and produces no
deliverable. Planners are told to choose it whenever the next step depends on
something nobody has established, and to work in two phases: inquiries until
every fact the deliverable needs is a settled question, then `code` milestones
that turn the answers into the deliverable and cite them. Asking one worker to
discover and deliver at once is how runs fail. In the foxess run, the
milestone that wrote the report was rejected twice, for unpinned numbers and
mis-typed addresses, and then abandoned.

```
# Pin the 16-bit literal-load formula

## Kind
inquiry

## Objective
Know how 16-bit LDR-literal loads resolve, so the surface probe can find them.

## Questions
1. Which base does a 16-bit LDR-literal use in this image: Align(PC+4, 4)?
2. Do all 0x3413 accesses go through the 0x587F0 pool entry?

## Known
- instrument `thumb_decode` (capstone, anchored by H4)

## Out of scope
- updating the probe
```

The spec has no Deliverable, Steps or Checks. Ratchet writes the check itself,
`ratchet lab verify --milestone N --questions K`, and the worker may change
only `lab/`. The check passes when:

- the notebook obeys the tools' rules, and every kept output matches its hash
  (a hand-edited notebook fails);
- every instrument runs and every anchor passes;
- every observation cited by this milestone's confirmed or falsified
  conclusions gives the same output when run again;
- at least one question is settled: a hypothesis tagged with its id (`Q1`)
  was confirmed or falsified.

So it is red before the work and green once something is truly established.
The worker gets an investigator's prompt: settle the questions by measuring,
since nothing worked out in its head counts. The reviewer judges whether each
settled answer is right, and accepts when they are, even if some questions are
still open. Ratchet keeps the settled answers (they are committed with the
notch) and tells the next planner which questions were settled, by which
hypotheses, and which are still open.

## Assets: reusable tools and data, under the same contract

Things a run needs repeatedly but that are not deliverables (a cross-disassembler,
a downloaded SDK, a large derived dataset) must not live in `/tmp` (wiped between
steps under the sandbox) or be committed to the working directory. They become
**assets**, and only through the normal milestone contract:

- The planner plans an **asset milestone** (`## Kind` → `asset: <name>`), typically
  because a worker stopped as **blocked** on it (below).
- The worker writes `recipe.sh` (builds into `$OUT`) and `PURPOSE`. It cannot write
  the working directory during an asset milestone. If the tool needs environment
  variables, a writable config directory or flags to run (home is read-only,
  `/tmp` is private), the recipe ships wrapper scripts in `$OUT/bin` that provide
  them, so the requirement is part of the reviewed, immutable asset.
- Ratchet runs the recipe itself, in a sandbox whose only writable path is `$OUT`,
  then runs the spec's checks against it at `$RATCHET_ASSETS/<name>`.
- The reviewer judges the recipe (pinned sources, builds only into `$OUT`) and the
  content listing. On accept the content is hashed, made read-only, and pinned in
  the run's manifest; on reject it is deleted.

The store is shared by every run of the repository
(`<git-common-dir>/ratchet/assets/`), keyed by recipe hash: an identical recipe
is reused instantly. `CATALOG.md` lists everything built so far so workers can
reuse a recipe verbatim. Pinned assets are re-verified before every `ratchet run`;
a modified asset escalates. `ratchet assets rebuild` re-runs recipes for missing
content and installs the result only if it hashes identically.

```
ratchet assets            # this run's assets + the shared catalog
ratchet assets rebuild    # restore missing assets from their recipes
```

| What | Where | Gets there by |
|---|---|---|
| Deliverables | working directory | code milestone, committed as a notch |
| Reusable tools and data | `$RATCHET_ASSETS/<name>` (read-only) | asset milestone with a reviewed recipe |
| Knowledge | `STATE.md`, `DEAD_ENDS.md` | planner, ratchet |
| Scratch | `/tmp` | wiped when the agent exits |

**Change flags** guard the boundary: for each code milestone ratchet writes
`flags.md` listing files changed outside the spec's `## Allowed paths`, binary
files, files over `limits.max_file_bytes`, and `.gitignore` edits. Flags are not
rejections (some binaries belong in the repo), but the reviewer must address
each one.

## Guarantees ratchet enforces (not just asks for)

- **Checks are run by ratchet**, not reported by agents. A reviewer `accept` with
  failing checks is overridden to `reject`.
- **Red/green checks**: when a spec is written, ratchet runs its checks against
  the tree as it stands, before any worker starts. A check that already passes
  cannot show that the work was done, so the spec goes back to the planner,
  unless that line ends with `# green: <why red is not feasible>` (for
  example, a regression guard that must stay passing). The results are kept in
  `milestones/NNN/checks-before.md` for the reviewer. The reverse is caught
  too: a check marked `# green:` that FAILS before the work means the
  planner's premise about the tree or the environment is wrong, so the spec
  goes back with the failure, before a worker builds on it. `red_green: false`
  turns this off.
- **Environment failures are named as such**: when a failed check's output
  says a write outside the working directory was refused ("read-only file
  system", "permission denied"), `checks.md` says so, with the paths. Under
  the sandbox no change to the work can fix that. Milestone checks just carry
  the diagnosis to the reviewer and planner; goal checks that fail this way
  stop the run for a human (they are locked, and no milestone can change the
  environment), naming what to make writable (`sandbox.writable`).
- **Checks that cannot pass are caught early**: a `grep` without `-E` given ERE
  syntax (`{4}`, `|`, `[0-9]+`) treats it as literal text and can never match.
  Such checks are refused, in specs and in goals.
- **Named outputs are checked**: a file the spec names (backticked under
  `## Deliverable`, or a glob-free `## Allowed paths` entry) that the change
  does not touch is flagged to the reviewer.
- **Roles write only their own output directory**; ratchet validates it before
  anything reaches the run state, so agents cannot corrupt `state.json`, the
  ledger or `STATE.md`.
- **Read-only roles stay read-only**: edits by the planner/reviewer to the work
  tree are discarded; edits to the locked `GOAL.md` by any role are reverted (a human amends it
  while the run is stopped, see `ratchet resume`);
  a tampered worktree `.git` marker is restored. With the sandbox enabled these
  writes are refused by the kernel instead.
- **Output formats are validated**; an invalid output is retried once with the
  exact validation error, then the run escalates. The retry keeps the first
  try's files to repair, and if the first try ran out of time it is told so.
  Each rejection is an `invalid` ledger event with the reason, and the retry's
  prompt is kept beside the first (`*-retry.md`).
- **A role that runs out of time is resumed, not restarted**: its retry
  continues the stopped session (`harness.resume_args`, default `--continue`,
  in the same session directory) with a short prompt to write its files from
  what it already knows, instead of a fresh agent repeating all the reading
  and often running out of time again. A stalled agent starts afresh.
- **A harness that fails to start is reported as that**: one that exits
  non-zero within 30 s without writing a session transcript (a crash on
  startup, a bad flag) stops the run at once with its last output. It is not
  retried and not reported as the role's invalid output.
- **Reviewers know how the worker ended**: exit code, time used against the
  budget and, when it stopped early without running out of time, the
  harness's last output. A continuing worker is told the same.
- **Planners see what milestones cost**: each accepted milestone in their
  history shows its worker attempts, worker time against the budget and the
  size of the change, so they can size the next one.
- **Agents can check their own output before they stop**: the assessor,
  planner, reviewer, direction reviewer and curator get a `ratchet_validate`
  tool that runs exactly the validation ratchet applies when they exit (`ratchet
  tool validate`) and lists every problem, so a format error is fixed in
  seconds while the agent still has its context, instead of costing a retry by
  a fresh agent. It reads the run state and never writes. The tool is an omp
  extension ratchet writes to `<run dir>/tools/ratchet-validate.ts` and loads
  with `-e` (`harness.validate_tool`); validation after exit still applies.
- **Tool allow-lists**: the assessor, planner, reviewer, direction reviewer and curator get only
  `read, grep, glob, write, edit` (no shell, code execution, web search or
  subagents), so they cannot drift into doing a worker's job; the sandbox
  still decides where their writes land. Workers keep the harness defaults.
- **Every role is told its deadline** (a clock time) and to write its outputs
  early. Planners are told not to investigate (download, decode, run tools):
  an unknown fact becomes the next milestone instead, or, when one read-only
  command settles it, an assessment ratchet runs for them (above).
- **Right-sized milestones**: a spec with more than `max_deliverables` items is
  sent back to the planner. A rejected attempt whose worker used its whole
  time budget is not retried with the same spec: the planner is told the
  milestone was too big and must split it (slow tool runs become asset
  milestones, which run under `recipe_timeout` instead of the worker's budget).
- **Bounded loops**: `max_rejections` per milestone, then it is abandoned and
  re-planned; `max_consecutive_abandon` abandoned milestones escalate to a human;
  `max_consecutive_blocked` blocked attempts without an acceptance escalate too.
- **Timeboxes**: each role's `max_time` is passed to the harness and enforced by
  killing the process group after `kill_grace`.
- **Stuck agents**: an agent is stopped when nothing it writes (its session
  transcript, its log, its output files) has changed for `stall_after`
  (default 30m). The watchdog arms only once the harness has written to the
  session directory, so a harness that keeps its transcript elsewhere is never
  stopped for being quiet. After a worker that did not finish, ratchet reads
  its transcript (`milestones/NNN/attempt-K/trace.md`):
  - **a loop** (the second half of a reasoning block mostly repeating
    8-word sequences, or the same tool call 4+ times in a row): the same spec
    is retried with a note to the new worker, up to `max_stuck_retries` (default
    1; -1 disables). A watchdog stop is retried the same way.
  - **deliberation** (a third or more of the attempt spent in silences of 5
    minutes or more, which is how long silent reasoning shows): the milestone
    is too big to hold at once. It goes back to the planner, which is told how
    the worker spent its time and to make each step's output small enough to
    write early.

  Transcripts are read from the session directory: omp's JSONL, or any JSONL
  with `message.content` thinking/text and `toolCall`/`tool_use` items. A
  message is only written when it ends, so a long think is invisible until it
  stops. That is why a live stall check uses a generous limit, and the finer
  diagnosis happens afterwards.
- **Open questions are surfaced**: `ratchet confirm` warns when the goal's
  `## Open questions` still has items: agents will not ask, they follow the
  stated defaults. The confirmation and the round-up record which were open.
  `ratchet refine` settles them in conversation instead (below).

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
  #   .Role .Workdir .RunDir .OutDir .PromptFile .OutputFile .SessionDir .AssetsDir
  #   .MaxTimeSeconds .Milestone .Attempt .ValidateToolFile .RatchetBin .Tools
  # The element "{{.ExtraArgs}}" expands to the role's tools_args, the validate
  # tool's args, then its extra_args (rendered the same way).
  # The same values are exported as RATCHET_ROLE, RATCHET_WORKDIR, RATCHET_RUN_DIR, ...
  command: [omp, -p, --session-dir, "{{.SessionDir}}", --no-title, --cwd, "{{.Workdir}}", --add-dir, "{{.RunDir}}",
            --max-time, "{{.MaxTimeSeconds}}", --auto-approve, "{{.ExtraArgs}}", "@{{.PromptFile}}"]
  env: {}
  env_unset: [CLAUDECODE, CLAUDE_CODE_ENTRYPOINT]
  # argv template for a role's tools list, spliced in at "{{.ExtraArgs}}" only for
  # roles with one; {{.Tools}} is the comma-joined list (also $RATCHET_TOOLS).
  # Must reference {{.Tools}}. E.g. [--allowedTools, "{{.Tools}}"]; [] = harness defaults.
  tools_args: ["--tools={{.Tools}}"]
  # How the harness loads ratchet's validate tool for the roles whose output it
  # validates. The name joins the role's tools list; args are spliced in at
  # "{{.ExtraArgs}}" ({{.ValidateToolFile}} is the omp extension ratchet writes
  # into the run dir). {name: ""} turns it off, e.g. for a harness without -e.
  validate_tool: {name: ratchet_validate, args: [-e, "{{.ValidateToolFile}}"]}
  # How the harness loads the lab tools (calc, lab_catalog, lab_observe,
  # lab_hypothesis, lab_conclude); each role's share joins its tools list.
  # {args: []} turns them off.
  lab_tools: {args: [-e, "{{.LabToolFile}}"]}
  # Spliced in at "{{.ExtraArgs}}" when a role that ran out of time is retried,
  # so the harness continues its session in {{.SessionDir}}. [] = always start afresh.
  resume_args: [--continue]
  # interactive_command: [...]  # for `ratchet consult`/`refine`; default: command minus -p and --max-time
  # fallback: {extra_args: [--model, other]}  # model a declined task is re-submitted to

roles:                       # assessor | planner | worker | reviewer | direction | curator | consult | refine
  worker:
    extra_args: [--model, qwen3-coder, --thinking, low]
    max_time: 30m
  reviewer:
    extra_args: [--model, sonnet]
    # tools: [read, grep, glob, write, edit]   # the default for assessor/planner/reviewer
    # tools: []              # no flag: the harness's own default tools
    # command: [...]         # replaces harness.command for this role only

limits:
  max_iterations: 20         # planning rounds per `ratchet run`
  max_rejections: 2
  max_continuations: 1
  max_consecutive_abandon: 2
  max_consecutive_blocked: 3  # blocked attempts with no acceptance before escalating
  direction_every: 5          # planning rounds between direction reviews; 0 = off
  direction_escalate_at: blocker  # risk at which a direction review stops the run
  curate: true                # curation pass after each direction review
  fallback_hold_max: 8        # most milestones a role stays on its fallback model
  max_deliverables: 3         # list items allowed under a spec's ## Deliverable
  red_green: true             # checks must fail before the work (or say `# green: why`)
  stall_after: 30m            # stop an agent that writes nothing for this long; off = never
  max_stuck_retries: 1        # retries of a spec whose worker stalled or looped; -1 = none
  assessment_rounds: 2        # times one milestone's planner may stop for one-off assessments; -1 = none
  assessment_budget: 5m       # wall time for standing assessments before each plan
  max_state_lines: 80
  check_timeout: 10m
  kill_grace: 2m
  recipe_timeout: 30m       # building one asset
  max_file_bytes: 1048576   # larger files in a code change are flagged

# prompts_dir: ~/ratchet-prompts   # <role>.md overrides the built-in prompt
# worktree_root: ~/worktrees
lab:
  preferred_language: go          # proposed for a lab when neither the project's code nor a domain library calls for another
```

## Sandbox (bubblewrap)

```yaml
sandbox:
  mode: bwrap                 # default: none
  writable: [~/.omp, ~/.cache]                  # the harness's state, toolchain caches
  read_only: [~/.omp/agent/config.yml, ~/.omp/agent/skills, ~/.omp/plugins, ...]
  scratch: [~/.omp/natives]   # look writable, but writes are discarded on exit
  hide: [~/.ssh, ~/.gnupg, ~/.aws, ~/.config/gh] # replaced by empty read-only dirs
  unshare_net: false          # true also blocks localhost model servers
  extra_args: []              # appended to the bwrap command line
```

With `mode: bwrap` every agent and every check runs under
[bubblewrap](https://github.com/containers/bubblewrap) (unprivileged; needs user
namespaces). The filesystem is read-only except:

| | worktree | worktree `.git` marker, repo `.git/`, run dir | role output dir | `writable` |
|---|---|---|---|---|
| worker, checks | **rw** | ro | rw (worker) | rw |
| assessor, planner, reviewer | ro | ro | rw | rw |

`/tmp` is private, the agent runs in its own PID namespace (it and all its
children die with ratchet), and `read_only` re-protects paths inside `writable`
ones. The defaults keep omp's config, skills, plugins and memories read-only,
so an agent cannot plant something that runs later outside the sandbox.
`scratch` directories are for tools that insist on writing somewhere an agent
must not leave anything: they are mounted over a private overlay (bubblewrap
0.9+), so writes succeed but vanish when the process exits. omp touches its
native-addon cache at startup and fails if it cannot (since 19.x), yet that
addon is later loaded outside the sandbox, so `~/.omp/natives` is scratch by
default; scratch wins over a `read_only` entry for the same path. Because
the git directory is read-only, agents can `git diff`/`log`/`status` but not
commit, stash or reset.

Debug what a harness needs with the role's exact profile:

```
ratchet sandbox -- omp -p "say hi"          # worker profile (default)
ratchet sandbox --role reviewer -- bash      # interactive shell
ratchet sandbox --print -- true              # show the bwrap command
```

**Limits:** the sandbox restricts writes, not reads (beyond `hide`) or the
network, so a malicious agent could still read and send out data. Without the
sandbox, agents run with your user's full permissions (`--auto-approve`); the
worktree isolates git history, not the filesystem.
