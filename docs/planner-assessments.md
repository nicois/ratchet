# Plan: planner-commissioned assessments

## Problem
The planner and direction roles are read-only and cannot execute code. On the
`the-wifi-password-used-by-0ba0e5` run this caused real damage:
- **C3**: the planner doubted a correct result (`md5("12345678")=25d55ad2…`),
  citing `e10adc39…` — which is actually `md5("123456")`. The doubt became a
  permanent concern; the direction reviewer inherited the same error.
- **m003 respec**: a planner off-by-one (`0x817F5:0x817FE` = 9 bytes vs a
  10-byte literal) burned a whole milestone.
- **C4/C5/C6**: more planner offset/counting errors, all caught downstream.

A single `python3 -c …` settles each. But granting the planner execute access
is the wrong fix.

## Principle
**The planner commissions observations; it never performs them.** Giving the
planner execute access collapses the plan/work boundary ("a role that cannot
run tools cannot drift into doing a worker's job") and produces evidence that
never lands in file-state. Read-only + captured + reviewed is *not* on that
slope — it is just another recorded fact.

## Decision
Build **one** first-class concept — an **assessment**: a planner-commissioned,
read-only, captured observation with a one-off/standing flag. Model it on the
concerns subsystem (registry file + ledger events + raised/weighed/closed
lifecycle). Fold "worker pre-handback intel" in as *an assessment attached to
the current milestone*, not a separate mechanism.

Assessment vs check: a **check** gates acceptance (binary). An **assessment**
informs the next plan (produces evidence, may have no verdict). They share the
runner; keep the meaning distinct.

### One-off
Settles a factual question *before* the planner commits a milestone to it.
Would have killed C3 and prevented the m003 respec.

### Standing
Re-run before each planning round until cancelled — effectively CI for the
planning loop (planning-time invariants / regression guards). Nothing does
this today.

## Four decisions that need care
1. **Executor + sandbox** — reuse the *check runner's read-only profile*. An
   assessment must not mutate the worktree; that single constraint is what
   keeps the planner off the slope. Planner authors the question; a read-only
   executor runs it; output is captured.
2. **Vet the assessment itself** — a planner-authored probe can be as buggy as
   a planner-authored check (the off-by-one *was* in a check). Lean on the
   existing `--selftest` convention and/or a light review. Do not let the
   planner author and silently consume an unreviewed measurement.
3. **Standing lifecycle** — registration/cancellation, **staleness**
   (invalidate when the goal text or referenced offsets change), a per-plan
   cost cap, and failure semantics: annotate the next planner by default,
   escalate only through the existing threshold machinery.
4. **Don't overload "pass"** — keep assessment output out of milestone
   acceptance judgment.

## Honest caveat
For the *one-off* need alone, a read-only planner REPL that auto-appends to a
`planner-queries.log` in file-state gets ~80% of the value for ~20% of the
machinery, and is not on the slope if read-only + captured. The reason to
build the full first-class assessment anyway is the **standing** case: it needs
a registry regardless, and once that exists, routing one-offs through it is
nearly free and gives uniform review/audit.

## Suggested shape (to flesh out)
- `assessments.json` registry modeled on `concerns.json`
  (id, command, kind=oneoff|standing, status, origin milestone, last result).
- `ratchet assess` CLI (add / list / run / cancel), plus `--print`.
- Planner prompt: how to commission an assessment and read results.
- Engine hook in `stepPlan`: run due standing assessments before planning;
  surface one-off results to the planner; staleness check on goal/offset change.
- Reuse the check runner + its read-only sandbox profile; `--selftest`
  convention for trust.

## Separate follow-ups surfaced by the same review (not this feature)
- GOAL.md (locked) and RESOURCES.md assert "per-segment CRC32"; the image is
  esptool v1 (XOR byte + trailing SHA-256, no per-segment CRC32). Assessor
  baked a false premise into a locked goal. Consider: assessor accuracy, and a
  path to correct a locked goal's non-check prose (C1 stays open because no
  role can edit it).
- Goal check `grep -q Msn352L6 .patched` measures nothing meaningful and forced
  a non-functional plaintext-password write (Span B @ 0xD1) into the firmware —
  a check-gaming artifact / mild security regression. Consider guidance against
  plaintext-grep checks that don't verify behaviour.
