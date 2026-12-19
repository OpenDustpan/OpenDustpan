---
version: 1
---

## Why

**Persona: reader of the ADRs.** The project owner accepted option B of RFC 146 on 18 December 2026 (issue #2991). The decision is not in `docs/adr/`, so a reader of ADR 145 decision 14, ADR 362 decision 1 or ADR 391 decision 2 does not find the rule for the stored form of a notification filter.

## What Changes

- Add ADR 424: a notification filter stores the stable IDs of its unit and collection entries and a tools selector, and no name patterns. Each decision has the tag "(owner, 2026-12-18)".
- ADR 424 has the "Changes:" items: changes ADR 145 decision 14, extends ADR 362 decision 1, extends ADR 391 decision 2. ADRs 145, 362 and 391 get the reverse "Changed by:" items (ADR 296 decisions 3 and 6).
- Set RFC 146 to `status: accepted` and `adr: 424`, with its status line, its "Outcome" section and its row in `docs/rfc/README.md` (the RFC rules in `docs/rfc/README.md`, step 3).
- Regenerate `docs/adr/INDEX.md` with `make adr-index` and `.repowise/decisions.yaml` with `make adr-decisions`.

Out of scope: the code of the stored form. A separate change builds it.

## Usability

- The reader of ADR 145, 362 or 391 and of the index finds ADR 424 and the current rule for a notification filter with no other source.

## ADR check

- ADR 145 decision 14 (not owner-tagged): "A filter selects by type (`job.failed` or `job.*`), by object (a unit reference or `opentofu:shop/*`), and by a minimum severity." Changed by ADR 424, on the words of the owner.
- ADR 362 decision 1 (owner, 2026-11-08): "Every stored reference to an entity uses the stable ID of the entity [...]". ADR 424 extends it. No conflict.
- ADR 391 decision 2 (owner, 2026-11-20): "A name never decides a match, a grant or a rule." ADR 424 extends it, with no exemption. No conflict.

## Open questions

none

The owner decided the option (comment on issue #2991, 2026-12-18). RFC 146 open questions 3 and 4 are listed in ADR 424 "Not decided here" and go to the change that builds the stored form.
