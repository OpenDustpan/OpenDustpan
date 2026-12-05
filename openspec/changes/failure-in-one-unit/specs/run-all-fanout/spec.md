## ADDED Requirements

### Requirement: failed-unit-skips-dependents

When the apply of a unit of a change order that discovery made fails, the store SHALL mark the apply of each unit that depends on it, directly or through other units, `skipped`, in the same transaction, with the failed unit and its job. No apply job of a skipped unit SHALL start.

#### Scenario: A failed unit skips its dependent
- **WHEN** units `a`, `b` and `c` apply, `b` depends on `a`, `c` has no edge, and the apply of `a` fails
- **THEN** the apply of `b` is `skipped` with `a` and the job of `a`, no apply job of `b` starts, and the apply of `c` succeeds.

#### Scenario: A transitive dependent is skipped
- **WHEN** `c` depends on `b`, `b` depends on `a`, and the apply of `a` fails
- **THEN** the applies of `b` and `c` are `skipped`, each with `a` and the job of `a`.

#### Scenario: A start failure skips the dependents
- **WHEN** the start of the apply of `a` fails and `b` depends on `a`
- **THEN** the apply of `a` is `failed` with the reason, and the apply of `b` is `skipped` with `a` and an empty job.

#### Scenario: The failed unit has no new state version
- **WHEN** the apply job of `a` fails
- **THEN** `a` has no new state version.

### Requirement: skipped-ends-partially-applied

A skipped apply SHALL count as an apply that ended and did not succeed.

#### Scenario: The change order ends partially-applied
- **WHEN** the apply of `a` fails, the apply of `b` is skipped and the apply of `c` succeeds
- **THEN** the change order moves to `partially-applied` through `jobs-ended-some-failed`.

#### Scenario: A retry is a new plan revision
- **WHEN** the developer attaches a new plan revision to a `partially-applied` change order
- **THEN** the change order moves to `planning` and plans each unit of the new revision.
