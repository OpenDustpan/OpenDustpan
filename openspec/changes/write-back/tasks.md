## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Pieces, in the order of the pull requests

Each piece starts with its failing tests. Each guard has a test that fails when the guard is removed.

- [ ] 1.1 Move the interface `Prover` from `pkg/forge/github` to `pkg/forge`, with its conformance cases (issue 2469, item 2). Check: `go test ./pkg/forge/... -count=1`
- [ ] 1.1a Add `Reviews.FindReview` to the port, its conformance cases and the GitHub adapter: the review request of a branch in every state, only when the connection opened it. Check: `go test ./pkg/forge/... -count=1`
- [ ] 1.2 Add the editors in NEW package internal/configedit for `*.tfvars.json` and `Pulumi.<stack>.yaml`, with a table of hostile files and a fuzz test: only the named keys differ after an edit. Check: `go test ./internal/configedit/ -count=1`
- [ ] 1.3 Add the executor and the worker of the deliver phase in NEW package internal/writebacksvc: the base commit, the changed key, the lookup, 5 attempts, the review request, a review request that is merged or closed before a takeover, the runner pool before the push, the crash after the commit, and the cleanup after a failure. Check: `go test ./internal/writebacksvc/ -run TestDeliver -count=1`
- [ ] 1.4 Write the `security` audit entry for `forge.ErrUntrustedCommit` and fail the job with no retry (issue 2466). Check: `go test ./internal/writebacksvc/ -run TestDeliverUntrustedCommit -count=1`
- [ ] 1.5 Add `edits` to the body of the job start route and the write-back path of the planner: the start action `unit:write-back`, the executor `write-back` before the first authorization, `job.ValidateEdits` with the files of the unit, one trial of the edit on the base commit, the runner pool after the authorization, and the base commit. Rows: a caller without the action in a namespace with no pool gets 403 and not 409; a body with `delivery`, or with `edits` and `location` or `pool`, gets 400; an edit of the file of a different stack gets 400; an edit of a `secure` value stores nothing. Check: `go test ./internal/api/jobs/ ./pkg/dustpan/ -run WriteBack -count=1`
- [ ] 1.6 Record the merge and the close of the review request from the webhook and from one read at start. Add the handlers of `job.abandon` and `job.verify`. Rows: a merge into a different branch, a merge with no edit in it, a squash merge, a merge before the record of the delivery, and a read that fails. The operation `job.review-watch` reads one time after the delivery and does not poll. Check: `go test ./internal/writebacksvc/ -run TestReview -count=1`

- [ ] 1.7 Add the route that returns the edits of one job with the old and the new value. Rows: a principal who may approve, one who may start, one who may only read (403), a principal of another namespace, a job with no edits, an old value that is `secure`, and an audit entry with no value. Add the conformance case that no event changes the edits. Check: `go test ./internal/api/jobs/ -run TestEdits -count=1`

## 2. Side effects (computed from main)

- [x] 2.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 3. Definition of done

- [ ] 3.1 Add the e2e step in NEW file e2e/write_back_test.go with the real binary over TLS and the fake GitHub host, on SQLite and PostgreSQL, for both tools: an edit opens a review request, the plan after the merge shows the edit, a direct push with the option, an error that can pass retries, and a refused error fails the job. Check: `make e2e E2E_RUN=write-back`
- [ ] 3.2 Document the body and the answers in docs/reference/jobs-api.md, and write the NEW guide docs/guides/unit-config-edits.md. It shows the editable files first, one commit with its trailers, the author of the commit, that the value goes into git in plain text, a profile as the place for a secret, and that each reader of the repository can see the address of the author. Check: `make docs-lint`
- [ ] 3.3 Do the usability check from the guide alone, and run the full check. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).
