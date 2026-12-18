---
version: 1
---

## Why

**Persona: reader of the ADRs.** ADR 129 decision 8 puts the model adapters under `pkg/modeladapter/`. ADR 272 decisions 1 and 4 put an adapter that the SDK port closure does not reach in `internal/`, so the model adapters live in `internal/modeladapter`. ADR 129 has no link to this change, and a reader of ADR 129 does not find the current rule.

## What Changes

- Add the item "ADR 272 changes decision 8: the adapters live in `internal/modeladapter`." to the "Changed by:" list of ADR 129. ADR 296 decision 8 allows a backfill item for an ADR before ADR 296.
- ADR 272 is before ADR 296 and has no "Changes:" list, so it gets no reverse item.
- Regenerate `docs/adr/INDEX.md` with `make adr-index` and `.repowise/decisions.yaml` with `make adr-decisions`.

Out of scope: any new route, action, error code or change of behavior.

## Usability

- The reader of ADR 129 and of the index finds the current rule for the adapter packages with no other source.

## ADR check

No ADR is touched in its decisions. The change adds one "Changed by" item, in the form of ADR 296 decisions 3, 6 and 8. It records the link that ADR 272 decisions 1 and 4 already make.

## Open questions

none
