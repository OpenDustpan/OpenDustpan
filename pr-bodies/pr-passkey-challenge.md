## What changed and why

Closes #2504

A start of a passkey sign-in needs no account, and it stored one challenge row. A caller with many source addresses could fill the 10,000 open challenges. Then every passkey sign-in answered 503, a break-glass sign-in included. This is the fix that ADR 333 decided.

```text
POST /sign-in/passkey/begin
  budget of the address -> challenge -> sealed cookie __Host-dustpan_passkey
  (before: a row in passkey_challenges, with three counts)

POST /sign-in/passkey/finish
  cross-site check -> budget of the address -> delete the cookie in the browser
  open the cookie (purpose, expiry)
  compare the challenge of the response, in constant time
  passkey, owner, suspension -> signature -> user verification
  write the replay record        a second use is refused, a store error is 503
  record the use of the passkey -> session
```

- The cookie is `Secure`, `HttpOnly`, `SameSite=Strict`, and lives for 5 minutes. The session key ring seals it with its own purpose.
- The replay record uses the existing store of used sign-in tickets, under a name that no identity provider can have. The sign-in prune step now deletes the ended records. Before, nothing called that prune.
- The counts for each source, each site group and the installation are gone, with the error code `mfa.sign-in-source-limit`, two columns and three indexes. The stores and the schema refuse a sign-in challenge.
- The two budgets of each source address stay. A test spends the budget of 10,100 sources at both gates: a new source still gets in, so the limiter needed no fix.

- A client that closes its connection no longer stops the audit entry of its refusal, the unit of the failure budget or the count of the break-glass alert. This applies to the refusals of all sign-in methods that use the sign-in service.
- An address over a budget gets one audit entry for each minute, with the count of the refusals between two entries. Before, it got none.

### Difference from ADR 333

Decision 2 says that the server writes the replay record only after a successful sign-in. This change writes it after all checks of the response and before the session. Two servers can then not start two sessions from one response. The effect: a good response whose sign-in is refused later leaves a record too, for example a break-glass sign-in with no reason. The person starts again.

### Decisions that the ADR does not give

- A failed response does not use up the challenge in the server. The browser loses the cookie, and the failure budget of the address bounds the tries.
- A replay of a response of a break-glass account counts in its failure alert, because the passkey is known.
- A replay record lives 5 minutes longer than its challenge, for servers with different clocks.
- One browser holds one open sign-in. A start in a second tab replaces the first one.
- The checks of an end go on for at most 10 seconds after the client left. The start of the session does not.

### What a reviewer should know

- #5900 deletes the schedule `signin-prune`. This change prunes the replay records in that schedule, so #5900 must keep it. Without it, the table `used_tickets` only grows.
- People behind one address share the budgets of that address, a break-glass account included. So a caller behind the same address can still stop a break-glass sign-in with its own failures. The Consequences of ADR 333 keep these passkey budgets until a later decision. Issue #5965 holds that decision. Its pull request comes next.
- A start still adds to the shared count of its source address (`sign_in_failures`), as before. That table has no cap that refuses a sign-in.
- The schema baseline of both databases changes. A `dev` database needs `opendustpan dev reset`.

### Tests

The flood test failed on main at start 10,001 with 503. It passes now. The tests for a client that left and for the entry of a budget failed before their fix, and pass now.

Mutants ran with `go test -overlay`. They cover the guards that this change adds or moves, and not each guard of the route.

- First set, before the review: 34 mutants, 33 killed. The one that survived gives the relying party the challenge of the response in place of the challenge of the cookie. It is equivalent, because the comparison before it proved that both are equal.
- Second set, for the review changes: 13 mutants. 5 were killed. 8 have no result, because the disk was full: the context of the open of the cookie, the 2 budget refusals, the 2 parts of the key of their entry, the 2 checks of a missing sealer, and the check of a missing replay store.

## Use of AI tools

- Tool: Claude Code (Claude Opus 5.6)
- Parts it wrote: the code, the tests, the documentation and this text

## Checklist

- [ ] I understand all of this change and can explain it without the help of a tool.
- [x] Each commit is signed off (`git commit -s`).
- [ ] `make check` passes with zero findings. The output is below.
- [ ] A change to an endpoint passes `make e2e`.
- [x] A change that a user can see has its page in the user documentation.

## Output of `make check`

`make check` did not run. These checks ran:

```text
On d3cea740a (the last commit), before the disk was full:
go build ./...                                             ok
go test ./internal/mfasvc ./internal/signinsvc             ok
go test ./internal/api/server -run 'Passkey|SignIn'        ok
go test ./pkg/dustpan -run NewPasskeyService               ok

On ebad9ce or e79da7a (before the review changes):
make test-changed on ebad9ce                               failed: golangci-lint, go test
  golangci-lint: 1 finding (golines, e2e/coverage_signin.go), fixed in e79da7a
  go test: TestServeBlobDir failed (known flake #5447), and 4 packages
    did not build because build cache files were deleted during the run
go test on the 5 failed packages again                     ok
golangci-lint on the packages of the fix (e79da7a)         0 issues
nilaway on the changed packages, sqlc diff, sdk-surface,
  clients-check, nolint-check, files-check, subtestcheck   ok
go test -race: mfasvc, sessionkeysvc; the passkey tests
  of internal/api/server and pkg/dustpan                   ok
go test -tags e2e ./e2e, the 3 passkey tests               ok
make docs-lint (before the last docs edit)                 ok

Did not run on d3cea740a: golangci-lint, nilaway, make test-changed,
  make docs-lint, e2e.
Did not run at all: make check, the full make e2e, make vuln,
  make semgrep, make trivy, make trufflehog, make licenses.
```

🤖 Generated with [Claude Code](https://claude.com/claude-code)
