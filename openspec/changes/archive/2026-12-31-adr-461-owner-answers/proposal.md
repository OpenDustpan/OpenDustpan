Issue: #5860.

Short form: the ADR that records the answers of the project owner of
31 December 2026 to the seven questions of ADR 461. No product code, no spec
delta.

## Why

**Persona: operator.** An operator reads the decisions to learn what a restore
keeps shut off. ADR 461 is a proposal with seven open questions. The project
owner answered on 31 December 2026, and the decision record must state the
answers and the rules that follow.

## Evidence

- (read only) `docs/adr/0461-a-restore-keeps-shut-off-what-was-shut-off.md`:
  the status "proposed" and the section "Questions to the owner".
- The owner decision record of 31 December 2026 for #5889 gives seven answers in
  proposal order. Question 3 is strict for everyone, including a temporary
  administrator. Question 4 adds no password-reset exemption for a temporary
  administrator and keeps the two recovery actions of ADR 372 decision 6.
- The owner separated disaster recovery from online restore.

## What Changes

- Mark ADR 461 accepted (owner, 2026-12-31) and replace the questions with the
  seven answers and the rules that follow.
- Add the reverse "Changed by" items to ADR 389 and ADR 372. Regenerate
  `docs/adr/INDEX.md` and `.repowise/decisions.yaml`.
- No code, no spec and no behavior change. The build of the rules of ADR 461
  needs its own OpenSpec change and keeps its tasks open.

## Check

`make docs-lint`, `make adr-index` and `make adr-decisions` pass. `git diff
--check` reports nothing.

## ADR check

- ADR 70 decisions 7 and 24 (decisions of the project owner): ADR 461 changes
  them. Quote: "A restore by a caller without it replaces the other data and
  keeps the current access tables." and "The server refuses each change that
  leaves fewer than two working paths, a restore included."
- ADR 38 decision 8 (decision of the project owner): ADR 461 changes it. Quote:
  "Before it applies, the server takes a backup of the live data (ADR 30) and
  names it in the restore result. The operator can restore that backup to undo
  the restore."
- ADR 389 decision 3 (owner, 2026-11-20): ADR 461 changes it. Quote: "A restore
  by a caller with `server:restore-access` still takes `temp_admins` from the
  backup."
- ADR 372 decision 6 (owner, 2026-11-14): ADR 461 changes it. Quote: "A
  temporary administrator of a recovery, from the host command or from the
  route of signed-request recovery, can do exactly two steps with no fresh
  authentication".
- No conflict: the owner answered the questions of ADR 461 on 31 December 2026.

## Open questions

none

Considered: "Does question 3 allow an exception for a temporary administrator?"
No, the answer is strict for everyone. "Does question 4 add a password-reset
exemption?" No, ADR 372 decision 6 keeps its two recovery actions.
