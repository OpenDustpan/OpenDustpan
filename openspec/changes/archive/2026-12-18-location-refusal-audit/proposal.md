---
version: 1
---

Issue: #2222.

## Why

**Persona: site administrator.** A site administrator reads the audit log to see each call that the server refused. A job start (`POST /api/dustpan/v1/namespaces/{namespace}/jobs`) and a drift check start (`POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/drift-checks`) refuse a code location whose repository `job.CheckRepository` refuses, for example a URL with credentials or with an IP address as its host. The answer is 400 `job.invalid`. The refusal writes no audit entry, so the administrator cannot see a caller that tries such a location.

Evidence on main (2549019): the check returns before any call to the denial guard.

```
$ rg -n "CheckRepository" internal/api/jobs/start.go internal/api/drift/start.go
internal/api/jobs/start.go:474:		if err := job.CheckRepository(l.Repository); err != nil {
internal/api/drift/start.go:243:		if err := job.CheckRepository(body.Location.Repository); err != nil {
```

Both lines are in a function that has no `guard.Record` call (`startRequest` and `readStartBody`). The handlers send the error to `writeError` only.

## What Changes

- Each of the two handlers checks the repository of the location in a handler step `checkLocation`. A refusal writes a denied audit entry through the existing denial guard: the action `unit:run-plan`, the unit of the request and the fixed reason "the repository of the code location is not valid". The entry never holds the repository. The answer stays 400 `job.invalid`.
- The reference pages of the jobs API and the drift API state the entry.

Out of scope: the resolved-address check of the server fetch of the source and the host check of the `forge` git helper of the launcher. Neither code path exists on main: no type implements `source.Fetcher`, and the launcher answers `{}` to each git helper request. Each check lands with the code that it guards.

Upgrade path: none.

## ADR check

- ADR 250 (Defense in depth for security code), decision 3, "Fail closed and record: ... Every denial and every use of a privilege goes to the audit log." Not owner-tagged. Changed by ADR 382 (extends decision 3: "a repeated domain refusal writes its audit entry through the shared denial limiter") and ADR 396 (extends decision 5: "The server audits each call that reaches it"). Current rule: this ADR, with ADR 382, 396. The change applies these: the entry goes through the denial guard, which is the shared limiter.
- ADR 135 (The source pipeline), decision 2 (owner): "the job store starts one durable operation of the kind `source.fetch` ... speaks the git protocol over HTTPS to the forge, with the credentials of the forge connection". Decision 3: "The runner never connects to the forge for the code." Current rule: this ADR, with ADR 199, 213, 220, 222, 226. No conflict: the change does not touch the fetch.
- ADR 130 (Runner pools, runners and coordinators), decision 11: "`forge`: the launcher is the git credential helper of the step. It answers a short-lived read-only token of the forge connection of the job, for the hosts of that connection only." Current rule: this ADR, with ADR 164, 300, 343. No conflict: the change does not touch the launcher.

## Open questions

none

Considered:

- Which action does the entry name? `unit:run-plan`, the action of the route, as the other boundary refusal of the start (the break-glass reason) does.
- Does the entry hold the repository? No. The repository can hold a credential, and the answer does not repeat it either.
- Does a valid location write an entry? No. Only the refusal writes one; the tests of the start with a valid location keep their entry counts.
