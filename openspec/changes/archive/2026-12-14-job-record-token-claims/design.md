## Context

An access limit must read the ref of a job, whether the ref is protected, and the source of the start. Main keeps the ref and the source in the job record. It keeps no protected flag. The protected branches change over time, so the flag must be fixed at start, as the profile is.

## Decisions

1. **One new field, not a copy.** The spec gets `RefProtected`. The ref is `Spec.Location.Ref` and the source is `Job.Source`, so the record has one place for each fact and no copy that can differ.
2. **The server sets the flag at start.** The service sets it after the planner, as it sets the defaulted values. A planner and a request cannot set it. Reason: a value that a caller sets is not verified.
3. **A small port reads the protected branches.** The service config gets one port that answers whether a ref is protected in a namespace. A nil port answers `false`, which is the default of the source filter. An error from the port refuses the start. Reason: no silent fallback.
4. **Exact match only.** The source filter holds exact names. The check compares the whole ref to each name and does no cleaning.
5. **A pinned revision is never protected.** The runner checks out the commit when the location names a revision. The commit may be no part of the reviewed branch, so the flag is false and the port is not asked. The request and the planned location are both checked. Reason: fail closed, because the flag will gate credentials.
6. **No column.** The job body is JSON. The field is `refProtected` in the spec body, with a zero value of `false` for an absent field.

## Structure

The check of a ref lives in one method of the source filter, so the job service and every other reader use one rule. The service sets the field in one function and the store only copies it.

## Risks

- A stale flag: the flag is fixed at start, so a branch that became protected later keeps `false` in a running job. This is the safe side and the docs page says it.
- A ref that the forge writes as `refs/heads/main` does not match the name `main`. The result is `false`, the safe side.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| adapter | The source filter method matches a ref only when it equals a protected name. The adapter of the port reads the filter of the namespace and returns an error for an unreadable filter. | Send a glob, a prefix, a ref with a newline, an empty ref and a case change straight to the method and expect `false`. Make the filter store fail and expect an error. |
| service | The service sets the flag after the planner, refuses the start when the port fails, and ignores any flag in the plan of a planner. | Give a planner that returns `RefProtected` true for an unprotected ref and expect `false` in the job. Make the port fail and expect a refused start with no job. |
| store | The job body encodes the flag and decodes an absent flag to `false`. | Store a body with no field and expect `false`. Store `true` and read it back unchanged. |
| service (pinned revision) | The service sets the flag false when the request or the planned location names a revision, before the port is asked. | Start from a protected ref with a pinned revision, from the request and from the planner, and expect `false` and no port call. Remove the check and expect red. |
| handler | The start body has no field for the flag and refuses unknown fields. | Send `refProtected: true` in a start request and expect 400 and no job. |
