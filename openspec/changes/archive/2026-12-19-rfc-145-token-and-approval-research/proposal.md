No issue: the owner asked for this research directly.

Short form: a research note only. No product code, no ADR, no spec delta.

## Problem

**Persona: project owner.** RFC 145 has two open owner questions on an
operation that touches more than one workspace or stack. Question 2 asks
which units the token of such an operation can reach. Question 3 asks how
the plan, the approval and the apply bind together. The owner cannot decide
them without the facts of main, the precedent of other tools and the
options with their security effects.

## Evidence

- `docs/rfc/0145-one-environment-per-operation.md`, open owner questions 2
  and 3.
- ADR 416 decision 5 keeps the multi-workspace mode disabled until the owner
  decides.
- No note in `docs/research/` compares the options for these two questions.

## Fix boundary

Add `docs/research/rfc-145-multi-workspace-token-and-approval.md`, and one
paragraph in `docs/rfc/0145-one-environment-per-operation.md` that links the
note. No code, no ADR, no spec.

## Check

`make docs-lint` passes.

## ADR check

- ADR 15: an open question stays in an RFC until the owner decides. This
  change adds a research note and no ADR. Not owner-tagged.
- ADR 100 decisions 2 and 20, ADR 102 decision 7, ADR 299 decisions 9 to 12,
  ADR 401 decisions 3 and 6, and ADR 416 decision 5: the note lists them as
  the rules that apply now and does not decide them again. An option that
  changes one of them says so and leaves it to the owner.

## Open questions

none

The questions below apply to this change only. Considered: (1) the answers
to questions 2 and 3 of RFC 145: open, and they stay in the RFC, which the
owner decides. (2) The place of the text: a separate note that the RFC
links, as the other notes in `docs/research/` do.
