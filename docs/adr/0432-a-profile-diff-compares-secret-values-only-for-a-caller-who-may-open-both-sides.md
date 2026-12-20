# 432. A profile diff compares secret values only for a caller who may open both sides

Status: accepted · 2026-12-19. Records the decision of the project owner of 19 December 2026, on issue #5448

Changes:

- Changes ADR 202 decision 5: the diff answers `changed` or `unchanged` for a secret path only to a caller with `profile:open` on both sides. Every other caller gets `present` for a path on both sides.

## Context

ADR 202 decision 5 says what a diff answers for each secret path. A diff of two revisions, or of two profiles of one namespace, answers "for each path of a static secret, `changed` or `unchanged`, with no value". ADR 203 decision 12 gives the diff with no secret value to `profile:read`.

The security review of the diff found that this answer is an equality test of a secret value. A caller with `profile:write` and no `profile:open` saves a revision with a guessed value in `{"$secret": "<guess>"}`. Then it asks for the diff of the revision before and the new revision. The answer is `unchanged` when the guess is the value. With `toProfile`, the same caller tests a guess against a profile that it can only read. A short secret can be found with a few calls, with no `profile:open` and no reveal entry.

The owner, on issue #5448, 19 December 2026:

```text
"Owner decision, 2026-12-19: option B. A profile diff answers changed or
unchanged for a secret path only to a caller who holds profile:open on both
sides of the diff (both revisions, or both profiles with toProfile). Every
other caller gets present for a secret path on both sides, and added or
removed as before. Write-only use (save a secret without the right to read
it) stays supported; the diff must not give such a caller a yes/no test of a
guess."
```

## Decision

1. **Compare only with `profile:open` on both sides (owner, 2026-12-19).** The diff compares the values of a secret path only for a caller with `profile:open` on both sides. The sides are both revisions of one profile, or both profiles with `toProfile`. It then answers `changed` or `unchanged`, with no value.
2. **`present` for each other caller (owner, 2026-12-19).** A caller without `profile:open` on both sides gets `present` for a path on both sides. It gets `added` or `removed` for a path on one side. The server opens no value for that caller.
3. **Write-only use stays (owner, 2026-12-19).** A caller can save a secret without the right to open it. The diff gives such a caller no yes or no answer about a value.

## Consequences

- The diff service and the HTTP layer each check `profile:open` on both sides, so each layer stops the equality test alone. A failed check fails the diff.
- A diff with `showSecrets` stays as it was. It needs `profile:open` and a fresh sign-in, writes a reveal entry for each side, and answers the values.
- `present` is a new value of `change` in the diff answer. The diff route is a tool-neutral API, so the answer can change before 1.0 (ADR 73).
