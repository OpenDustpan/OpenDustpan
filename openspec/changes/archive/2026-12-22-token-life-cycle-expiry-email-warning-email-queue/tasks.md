## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.
- [x] 0.2 Look for the dependencies of a delivery on main: the dispatcher with routing of `Recipients`, a `notify.Contacts` implementation, an email `Sender` and the SMTP settings. Check: `rg -n "ContactsOf" --glob '!*_test.go' --glob '!pkg/notify/**' .` prints a match. It prints only the stub, so the delivery moved to #4153.

The dispatcher has a stub for `ContactsOf` that returns no contacts.
It routes subscriptions only. Personal delivery and SMTP remain blocked.
The local race tests cover the warning job on SQLite, the notification
service and dispatcher, and concurrent warning insertion on both stores.
The token and owner reads are separate from the outbox write. A change
between the final read and the write can leave a stale private warning.
No subscription receives these notifications. A future personal sender
must recheck the token and owner before sending.
The job runs as the housekeeping principal `housekeeping:token-sweep`. It
checks `server:manage-token-policy` on the installation before the scan and
before each outbox write. A denial reads nothing more, writes one denied
audit entry and fails the run. A server with no authorizer has no job.

## 1. Failing tests first

- [x] 1.1 Add the table test of the service: a personal token at 13 days gets level soon, at 2 days level imminent, at 20 days nothing; an expired, a revoked and a disabled token get nothing; a service, jwt-exchange and mtls-exchange token get nothing; a disabled owner gets nothing. Check: NEW TestTokenWarningsDue in internal/tokenwarnsvc fails on main: the package does not exist, and pkg/notify/notify.go:95-136 has no type `token.expiry-warning`.
- [x] 1.2 Add a test of the dedupe: two runs, and two services on one outbox, give one notification for each token and level; a rotation that moves the expiry gives a new one. Check: NEW TestTokenWarningsAreDeduped in internal/tokenwarnsvc fails on main: the NEW package does not exist, and pkg/notify/notify.go:95-136 has no type `token.expiry-warning` to append.
- [x] 1.3 Add a test that the notification holds the fixed attributes and no secret form, with a token name of CR, LF and 1000 characters. Check: NEW TestTokenWarningHoldsNoSecret in internal/tokenwarnsvc fails on main: the NEW package does not exist, and pkg/notify/notify.go:95-136 has no type `token.expiry-warning` to append.
- [x] 1.4 Add a test that the outbox error fails the run. Check: NEW TestTokenWarningsOutboxError in internal/tokenwarnsvc fails on main: the NEW package does not exist, and pkg/notify/notify.go:95-136 has no type `token.expiry-warning` to append.
- [x] 1.5 Add a test that the catalog has the NEW type and that `Validate` accepts the notification. Check: NEW case in pkg/notify/notify_test.go fails on main: the catalog at pkg/notify/notify.go:95-136 lacks the type (the unknown-type case at pkg/notify/notify_test.go:55 shows the check).
- [x] 1.6 Add a test in pkg/dustpan that the schedule list holds the NEW kind once, next to the inactivity kind. Check: NEW case in pkg/dustpan/schedules_internal_test.go fails on main: pkg/dustpan/schedules.go:85 builds no such schedule.

## 2. Implementation

- [x] 2.1 Add the NEW constant `TokenExpiryWarning` to the catalog in pkg/notify/notify.go and to `Types()`. Check: `go test ./pkg/notify/...` passes.
- [x] 2.2 Add `internal/tokenwarnsvc` with the contract of the design, the NEW file `internal/tokenwarnsvc/leak_test.go` and the constructor that checks the ports. Check: `go test ./internal/tokenwarnsvc/...` passes.
- [x] 2.3 Add the durable schedule kind and its job next to `kindInactivity` in pkg/dustpan/schedules.go (:57, :85, :172), and wire the service in `pkg/dustpan`. Check: `go test ./pkg/dustpan/...` passes.

## 3. Side effects (computed from main)

- [x] 3.1 Add the type to the notification reference in docs/reference. Check: `make docs-lint` passes, and the reference lists `token.expiry-warning`.
- [x] 3.2 Confirm that no route, authorization action or schema changes: the change adds a job and a type. Check: the route test lists no new route, and `sqlc diff` is clean.

## 4. Definition of done

- [x] 4.1 Write the docs in the same pull request: docs/guides/access-tokens.md gets the two warning times, the recipient, the dependencies for SMTP and the fact that service tokens get no email. Check: `make docs-lint` passes.
- [ ] 4.2 Moved to #4153, because no email sender exists: add an e2e step in e2e/tokenexpiry_test.go over the built server on SQLite and PostgreSQL. The credential is a personal access token created through `POST /api/dustpan/v1/me/tokens`, the CLI is the Pulumi CLI, the test SMTP server runs over TLS: create a token with a 10 day expiry, run the job, check one email at the level soon, advance to 2 days, check one email at the level imminent. Check: the e2e step runs on both stores.
- [x] 4.3 Run the usability check. Check: a Developer finds in the guide when the server records a warning, that this release sends no email, and the request that lists the expiring tokens. The reason of a skipped delivery moved to #4153.
- [x] 4.4 Run the full check. Check: `make check` reports zero findings. The notification carries token metadata to a person, so the job needs a security review. Confirmed by: CI, and an independent security review of the job on main at 2c28da7. The review found no way to use a fault. It found that the runner repeats a denied run, and each repeat writes one more audit entry. A pull request under #4153 corrects this.
