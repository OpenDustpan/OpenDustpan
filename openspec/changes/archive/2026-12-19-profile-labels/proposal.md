Issue: #1006 (part 2 of 4: labels).

## Why

**Persona: Namespace administrator.** A namespace administrator has many
profiles in one namespace and wants to find them by team and by environment,
as they find units by label. Today a profile has no label. The user path:

1. `PATCH /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/labels`
   with `{"labels": {"team": "payments", "old": null}}`. Errors:
   - a key or a value that breaks the label rule, or no `labels` object: 400
     `profile.invalid`. The one command that helps:
     `GET .../profiles/{profile}/labels`.
   - more than 32 labels: 422 `profile.limit`. The fix: delete a label with
     `null`.
   - a caller with no `profile:write`: 403 `access.denied`. The fix: a grant of
     a role with `profile:write`.
2. `GET .../profiles/{profile}/labels` reads the labels.
3. `GET .../profile-labels` answers each key of the namespace with its values,
   for a filter in a script or the console.
4. The docs page `docs/reference/profiles-api.md`, section "Labels".

No console screen and no CLI command change in this part.

## Evidence

- (read only) `pkg/profile/store.go` on the base branch has no label method:
  `rg -n "Label" pkg/profile/store.go` answers nothing.
- `rg -n "profile_labels" internal/store` on the base branch answers nothing.

## What changes

- `pkg/profile`: `Label`, `LabelKey`, `LabelChange`, `MaxLabels`,
  `CheckLabels`; `Store` embeds `LabelStore` (`Labels`, `SetLabels`,
  `LabelKeys`); `Written` gets `Labels`.
- Service: `Labels`, `UpdateLabels` (a JSON Merge Patch, `profile:write`
  only), `LabelKeys` (`profile:read` on the namespace). Each change writes an
  audit entry with each label before and after, and sends
  `profile.label-changed`.
- The conformance cases first, then the memory store, SQLite and PostgreSQL,
  the table `profile_labels` in both baselines, `backup.Tables`, the portable
  spec and the backup round trip.
- The routes, the docs page, the glossary term "Label" and an e2e step.

## ADR check

- ADR 202 decision 4 (not owner-tagged; Changed by: ADR 222, 224, 225 change
  decisions 6 and 7, ADR 341 changes decision 2; none changes decision 4;
  Current rule: this ADR with ADR 222, 224, 225, 341): "A profile has 0 to 32
  labels, each a key and a value, for views, filters and search (the label of
  ADR 51 decision 7). A label grants nothing.
  `GET /api/dustpan/v1/namespaces/{namespace}/profile-labels` answers each key
  with its values." The change does each. The key and value rules are the rules
  of a unit label (`GLOSSARY.md`, "Label").
- ADR 202 decision 2: "A change that no taint set holds, and a change of
  labels, needs `profile:write` only." Done.
- ADR 51 decision 7 (not owner-tagged): "Labels never grant access." No code
  reads a label for a grant.
- ADR 203 decision 12 (Changed by ADR 210 on decision 12; Current rule: this
  ADR with ADR 210, 222, 225, 241, 286, 300, 353, 392, 413): "`GET`, `PATCH
  /profiles/{profile}/labels` | `profile:read`, `profile:write`", "`GET
  /profile-labels` | `profile:read` on the namespace", "An update is a `PATCH`
  with JSON Merge Patch." Done.
- ADR 391 and ADR 362 decision 1 (owner): `profile_labels` keys on the profile
  ID.
- ADR 322: the baseline of each dialect changes in place.
- ADR 250: hostile tables at the store, the service and the HTTP layer.

## Open questions

none

Considered: (1) the label rules: the rules of a unit label, so one word means
one rule (`GLOSSARY.md`); (2) a lost update between two patches: the store
writes only when the profile still holds the labels that the service read
(`ErrConflict`); (3) the reason of the audit entry: the query value `reason`,
because the body is the merge patch of the labels; (4) the labels of a deleted
profile: the rows stay with the profile, and `GET /profile-labels` reads live
profiles only; (5) more than 32 labels: 422 `profile.limit`, as for tags.
