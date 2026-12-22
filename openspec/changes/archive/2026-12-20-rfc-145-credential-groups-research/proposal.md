No issue: the owner asked for this research directly.

Short form: a research note only. No product code, no ADR, no spec delta.

## Problem

**Persona: project owner.** On 2026-12-20 the owner accepted the member set
and the approval of the first research note for RFC 145. The owner did not
accept that each member of a run-all operation has the same pool, identity
and credential references, because a typical Terragrunt tree covers more
than one environment, region or account. The owner cannot decide the point
without the options, their security effects and the precedent of other
tools.

## Evidence

- `docs/research/rfc-145-multi-workspace-token-and-approval.md`, option 2B,
  point 4.
- ADR 416 decision 2: all user code of one environment is one trust domain.
- No note in `docs/research/` compares the options for members with
  different credentials.

## Fix boundary

Add `docs/research/rfc-145-credential-groups.md`, and one paragraph in
`docs/rfc/0145-one-environment-per-operation.md` that records the answers
of the owner and links the note. No code, no ADR, no spec.

## Check

`make docs-lint` passes.

## ADR check

- ADR 15: an open question stays in an RFC until the owner decides. This
  change adds a research note and no ADR. Not owner-tagged.
- ADR 416 decisions 1, 2 and 4, ADR 417 decision 4, ADR 429 decision 2,
  ADR 205 decision 6 and ADR 273 decision 5: the note lists them as the
  rules that apply now and does not decide them again. The recommended
  option needs new words in ADR 429 decision 2, which is owner-tagged. The
  note says so and leaves it to the owner. It changes no ADR.

## Open questions

none

The questions below apply to this change only. Considered: (1) the answer
to the point on credentials: open, and it stays with the owner. (2) The
place of the text: a second note in `docs/research/`, because the first
note is merged and records the state before the answers of the owner.
