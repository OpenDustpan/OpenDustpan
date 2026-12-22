## What changed and why

Issue: #4064

Change: openspec/changes/mfa

This is part 2 of 3 of the change. It is on top of part 1. It adds the settings, the route of the second factor and the documentation.

- `mfa.enabled`, `mfa.requireForAll` and `mfa.enrollmentGraceDays` are settings of the installation.
- A correct local or LDAP password answers 202 with a sealed pending cookie when the person needs a second factor. No session starts.
- `POST /api/dustpan/v1/sign-in/second-factor` takes a passkey, a TOTP code or a recovery code, and answers 204 with the session cookie. `POST /api/dustpan/v1/sign-in/second-factor/passkey-options` gives the options of a passkey.
- Each refusal has one answer (401 `mfa.second-factor-failed`), one audit entry with the cause, and spends one unit of the password budget of the address.
- The counts of wrong passwords stay until the full sign-in is complete.
- A recovery code signs the person in and gives no fresh step.
- The list of locks and the unlock of a local user include the count of the wrong second factors.
- A server with the settings and a store that cannot keep a factor refuses each password while `mfa.enabled` is on.

### The server refuses the settings that lock a person out

A person with no factor cannot enroll one at the sign-in yet. The session that only lets a person enroll a factor comes with the change app-level-second-factor-totp. The pull request that adds it removes these refusals. Until then, only a test can turn the settings on.

- `mfa.requireForAll` at `true`: the settings API answers 400, and a static value stops the start.
- `mfa.enabled` at `true` together with `signIn.localPassword.enabled` at `"true"`: next to an SSO provider, a local user with no factor would get no session. The transaction of each settings change refuses it, for each order of the changes. The start refuses it when a static value makes the pair. A value that a static value hides counts too. The rule does not look at the providers, so it also covers a provider that comes later. With no value of its own, the password sign-in is off next to an SSO provider, so nobody is locked out.

`mfa.enabled` alone stays possible, because it has a working use: a person can add a passkey on main today, and a password then needs that passkey.

A stored value that the server does not read, for example from a backup of another version, is visible. The start writes one warning with the key and the reason. The settings API shows the effective value, and the reason in the new field `ignoredReason`. If the database already holds the pair of the second rule, for example after a restore, the server starts, writes a warning, and still takes other settings changes. Next to an SSO provider, a person with a password and no factor cannot sign in until someone changes one of the two values. A stored key that this version does not declare gives no warning.

The e2e test signs in with a password alone while `mfa.enabled` is on, in an installation with no SSO provider and no value of the password setting. Another e2e step signs in a break-glass account while `mfa.enabled` is on.

One limit stays: the start checks the static values one time. The `opendustpan` binary has a static layer that does not change after the start. A program that embeds the SDK and changes its static layer later is not checked again at that moment.

`mfa.enrollmentGraceDays` has no effect yet, and the guide says so. No route enrolls a TOTP factor or recovery codes yet, so a passkey is the only factor that a person can add.

### Differences between the change and main (task 0.1)

- The options of a passkey have their own route. The API description refuses a 204 answer on an operation that also has a body.
- A server that cannot read the policy or the factors answers 503 `mfa.unavailable` and gives no session.
- `mfa.requireForAll` has no effect while `mfa.enabled` is off. Else nobody could enroll the first factor.
- A change of the sign-in settings does not end a pending sign-in, which lives 5 minutes. The guide says so.
- The tests of the gate rule use the real server (`pkg/dustpan/mfa_signin_test.go`), so they cover the wiring too.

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
