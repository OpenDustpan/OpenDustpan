## What changed and why

Issue: #4064

Change: openspec/changes/mfa

This is part 1 of 3 of the change. It adds the gate between a password and a session. No route uses it yet, and no server declares the settings, so nothing changes for a user. Part 2 adds the route, and part 3 the fresh step.

- `internal/mfasvc.Gate` turns a correct password into a pending sign-in when the person has a factor, when `mfa.requireForAll` is on, or when an SSO provider exists next to the password sign-in.
- The pending sign-in is only a sealed cookie. It names the person, the provider, the time of the password and the session generation. No table holds it, as ADR 297 decides.
- The gate gives the session only after a passkey, a TOTP code or a recovery code. It adds each attempt to one count for the person before it checks the factor. 10 attempts with no session lock every factor of the person for 30 minutes (ADR 285 decision 14). Only a session clears the count.
- The lock writes an audit entry and the notification `sign-in.locked`. A sign-in with a passkey alone reads no lock.
- `internal/totp` makes and checks the TOTP codes, and seals each secret with the installation key.
- `pkg/mfa` declares the settings. A change that makes the installation less secure needs a fresh step.
- The declaration refuses `mfa.requireForAll` = `true`. A person with no factor cannot enroll one at the sign-in yet, so the value would lock that person out.

### Differences between the change and main (task 0.1)

- The change stored the pending sign-in in a table and voided it after 5 attempts. ADR 297 is newer and keeps it in the cookie only, so I changed the text of the change and the gate to match. `mfa.PendingStore` and its table have no caller now. A later pull request removes them.
- ADR 297 decision 6 also binds the cookie to a refresh key of the browser. No sign-in on main has that key yet, so the change records it as open.
- A copy of the cookie works until its end after 5 minutes, but each use needs another good factor. ADR 297 accepts this.
- The gate refuses the second factor after a change of the session generation of the person.
- A suspended passkey and a disabled TOTP factor still count as a factor. If not, a person who can suspend a factor could turn the sign-in into a password only.
- The server cannot deliver a notification to one person yet, so only the administrators get the alert of a lock.

### Break-glass and the lock of the factors

The lock of 10 wrong factors applies to a sign-in with a password. A break-glass account has no password sign-in: it signs in with a passkey alone, and that path reads no factor lock. The gate also refuses a pending sign-in that names a break-glass account. So wrong factors from the outside cannot lock a break-glass account.

### One line with `//nolint:gosec`

`internal/totp/totp.go:11` imports `crypto/sha1` (linter: gosec, G505). The authenticator apps of RFC 6238 use HMAC-SHA-1, and HMAC does not need the collision resistance that SHA-1 lost. The check `nolint-check` fails until the pull request has the label `nolint-approved`.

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
- [ ] A change that a user can see has its page in the user documentation. (Nothing that a user can see. Part 2 has the page.)

## Output of `make check`

Not `make check`. `make test-changed BASE=origin/main` ran one time, on part 3, which contains parts 1 and 2. The disk became full during that run. I fixed what it found, and then ran only the failed steps and packages again:

```text
go build ./...                      ok
go mod tidy -diff                   ok
sqlc diff                           ok
make sdk-surface                    ok
make clients-check                  ok
make nolint-check                   FAIL: internal/totp/totp.go:11 (part 1, see above)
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

Part 1 alone: `go build ./...` ok, and `go test ./internal/totp ./internal/mfasvc ./pkg/mfa/...` gives 288 passed.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
