## What changed and why

Issue: #4064, part of #5415

Change: openspec/changes/mfa

This is part 3 of 3 of the change. It is on top of part 2. It completes the last task and archives the change.

On main, the reveal of a secret reads only the time of the sign-in. So with built-in MFA on, a session that started with a password alone could reveal a secret, also for a person who has a second factor.

- `sessionauth.Checker.CheckSignIn` is the one check of a sign-in for the reveal routes of the Pulumi, TFE, profile and issuer APIs. These APIs share one checker, so the server sets the rule one time.
- With `mfa.enabled` and `freshAuthEnabled` on, the kind of the fresh fact must count for the person. A password alone gets 403 `mfa.fresh-step-required` with the path of a new sign-in.
- With `mfa.enabled` off, the rule of main stays: the age of the sign-in decides.
- The access token service asks the same rule. It is a second layer after the handler.
- An error of the policy or of the factors refuses the step.

A change of a trust rule bundle also uses the check, in the service.

### Fixes of the second review

- A client that closes the connection cannot stop the entry of a refused passkey, of a refused sign-in or of a refused passkey sign-in body.
- A trust rule write whose fresh step check could not run writes an entry with a fixed reason. The write failed closed before too.
- New tests cover the fresh step of the break-glass actor, and the refusal of a redeem by a session that can give no step. Each of the 8 new mutants makes a test fail.

A follow-up is open: a refusal in `internal/localusersvc/service.go` and two in `internal/api/trustrules/handlers.go` still write their entry with the context of the request. The refusal holds, but a client that disconnects can stop the entry.

### What stays of #5415

With `mfa.enabled` off and `freshAuthEnabled` on, a password alone still passes the reveal routes for a person who has a passkey. ADR 301 decision 12 applies its rules only while MFA is on, so this change does not touch that case. The installation API already refuses it.

### Removal of each guard

Each mutant is one temporary edit, run with `go test -overlay`. The named tests failed for each of the 9 mutants: the rule is not wired, the rule always answers "MFA is off", a password always counts, a stale step passes, an unknown verdict passes, an error of the rule passes, the check of the token service is gone, an error of the policy passes, and the gate has no open check.

## Owner-approved text (optional)

None.

## Use of AI tools

- Tool: Claude Code
- Parts it wrote: all of the code, the tests and the text.

## Checklist

- [ ] I understand all of this change and can explain it without the help of a tool.
- [x] Each commit is signed off (`git commit -s`).
- [ ] `make check` passes with zero findings. The output is below.
- [ ] A change to an endpoint passes `make e2e`.
- [x] A change that a user can see has its page in the user documentation.

## Output of `make check`

Not `make check`. `make test-changed BASE=origin/main` ran one time, on part 3, which contains parts 1 and 2. The disk became full during that run. I fixed what it found, and then ran only the failed steps and packages again:

```text
go build ./...                      ok
go mod tidy -diff                   ok
sqlc diff                           ok
make sdk-surface                    ok
make clients-check                  ok
make nolint-check                   FAIL: internal/totp/totp.go:11 (part 1, needs the label nolint-approved)
golangci-lint run <changed>         0 issues (second run, after 6 findings)
make nilaway ./internal/signinsvc   pass (second run, after 1 finding)
go test <changed and importers>     181 packages ok in the first run
go test <the packages that failed>  ok in the second or third run, on the last commit of part 3 for pkg/dustpan and cmd/opendustpan
```

The failed tests of the first run: `TestServeBlobDir` (known flake, #5447), `TestToolNeutralAdaptersUseProblemWriter`, `TestEveryFreshCallSiteUsesPolicy`, `TestThreatStep4CheckAuthorization` and three `TestTrustNamespace` tests. The last six needed the new routes and call sites in their lists, or the session check in their set-up. The other packages did not build, because the disk was full.

After that run, two groups of commits came: the refusal of `mfa.requireForAll`, and the fixes of the second review. For them I ran the lint and the tests of the changed packages, on the last commits of parts 2 and 3:

```text
part 2: golangci-lint run <8 packages>          0 issues
part 2: go test ./pkg/dustpan ./internal/api/server ./pkg/mfa          ok
part 3: golangci-lint run <8 packages>          0 issues
part 3: go test ./internal/api/... and the changed services            40 packages ok
part 3: go test ./pkg/dustpan ./internal/api/server ./internal/sessionauth ./internal/signinsvc   ok
part 3: go test -tags e2e ./e2e -run 'MFA|SecondFactor|Passkey'        ok
semgrep scan --config .semgrep <changed files>          no finding
```

I did not run `make vuln`, the registry rules of `make semgrep`, `make trivy`, `make trufflehog`, or the race detector here. CI runs them.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
