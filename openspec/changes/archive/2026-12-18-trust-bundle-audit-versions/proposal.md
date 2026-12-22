Issue: #3551.

## Why

**Persona: namespace administrator.** A namespace administrator reads the audit log of a namespace to learn which trust bundle version was active at a time, and which versions a save removed.

The user path:

1. **API.** `PUT`, `PATCH` and `DELETE` on `.../trust-bundles` save, rotate and delete versions of the bundle.
2. **API.** `GET /api/dustpan/v1/audit?organization=<namespace>` lists the entries.
3. **Docs page.** `docs/reference/trust-rules-api.md`.

| Error | What the person sees now | The command that helps |
| --- | --- | --- |
| Save 6 bundles, then delete version 2 | Seven entries, none of which names a version. A save past 5 versions deletes the oldest version, and no entry names it. | `GET /api/dustpan/v1/audit?organization=<namespace>` |

Evidence on main:

- `internal/trustrulesvc/service_bundle.go` `DeleteBundleVersion` passes `s.bundleEntry(e, ns, "", ActionBundleDelete)` with no `Changes`.
- `bundleSaveEntry` and `bundleRotateEntry` set only `bytes` and `overlap`.
- `internal/store/trustrulestore/bundle.go` `PlanBundle` computes `Next`, `Active` and `Retired` in the transaction, and `internal/store/{sqlite,postgres}/trustbundles.go` `insertBundleVersion` deletes the `Retired` versions. No entry receives them.

## What changes

- The store adds the changes `version`, `active` and `retired` to the entry of a save or a rotate, from the plan of the write, in the same transaction.
- The store adds the change `version` (old value) to the entry of a delete.
- The service keeps `bytes` and `overlap`.
- No API shape changes. The entry has more `changes`.

## ADR check

- CLAUDE.md "No magic": "Each automatic action writes a record of who or what did it and why." The retirement of an old version is an automatic action of a save; the entry of the save now names it.
- ADR 60 (audit log port): an entry commits with its change. The changes are added inside the transaction of the write. No owner-tagged decision is touched.

## Open questions

none

## Considered questions

- Where to build the changes: only the store knows the plan (the new number, the active version, the retired versions) once it holds the row lock, so the store adds them. A value from the service could differ from what the write did under a concurrent write.
- One entry or one entry for each retired version: the retirement is part of the save, so the save's entry names it. One entry keeps the write and its record in one row.
- The format of `retired`: the numbers in ascending order, separated by commas, in `old` (the versions existed before and not after).
