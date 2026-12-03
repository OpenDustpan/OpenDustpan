## Task 6.3 (review fixes)

- Fixed secret leak in `e2e/job_log_redaction_test.go`: `runGuideCurlCommand` no longer replaces `$TOKEN` with the real token and no longer prints the expanded command. The guide text keeps the `$TOKEN` placeholder, the token travels in `cmd.Env` as `TOKEN=<token>`, and failure output prints only the placeholder text. `redactGuideReplacer` now fills only non-secret placeholders (`$SERVER`, `{namespace}`, `{job_id}`, example version/match).
- Fixed `docs/guides/jobs.md`: the version-ID section now says an old version shows under `earlier` of the step, and Errors item 4 names `earlier`/`log` explicitly.

## Checks run (this turn)

- `go test -tags e2e -count=1 -run TestJobLogRedactionGuideCommands ./e2e/` — pass.
- `go test -tags e2e -count=1 -run TestDocsJobsRedactSectionNamesRealRoutes ./e2e/` — pass.
- `go vet ./e2e/` — pass (no output); `golangci-lint run --allow-serial-runners ./e2e/` — 0 issues; `gofmt -l e2e/job_log_redaction_test.go` — clean.
- `make docs-lint` — no findings for `docs/guides/jobs.md` (target reports only pre-existing ADR passive-voice notes, 0 hard violations).

## Actions for a person

- Schema contract: `redactions` and `redaction_targets` in the baselines and `pkg/backup/portable_tables.go` differ from the stored schema table in `design.md` (`audit_hash`, `actor_subject`, `actor_token_id`, `actor_job_id`, `tool`, `item_key_id`, `blob_keys`; `done_at_ms`, `attempts`, `last_try_at_ms`, `last_error`). Decide which shape stands, then change `design.md` or the migration. Agents do not edit the spec.
- Denial audit for redaction is written at the HTTP handler (`internal/api/jobs/redact.go`), because `pkg/job` has no audit port. If the owner wants it in the service, add an audit port to `ServiceConfig`.

## For the pull request description

- Review fixes: `logOfRow` searches only the matched step; `RequeueShreds` takes a `namespace.Fence` and scopes the requeue to its namespace; redaction refusals are audited at the handler; hostile tests added for the jobstore, adapter, artifact store and in-memory store guards.

- Task 6.3: added `TestJobLogRedactionGuideCommands` in `e2e/job_log_redaction_test.go` to run each command from the `## Redact a log` section of `docs/guides/jobs.md` against a real e2e server, checking statuses and fields named by the guide.

## Confirmed by the driver
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (review 2 asked for changes)
- Ladder round 2: step 2, implementer opencode opencode-go/muse-spark-1.3-contributor, reviewer claude haiku (review 1 asked for changes)

- Round 9: do only task 6.3; add test that runs each command from docs/guides/jobs.md Redact a log section; no server code changes.
