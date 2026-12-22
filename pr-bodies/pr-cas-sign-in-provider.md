## What changed and why

Issue: #4135, part of #2915 and #2929

Change: openspec/changes/sign-in-methods

Part 2 of 4: sign-in through a CAS server. It is stacked on `claude/oauth-subject-sub-only`. It carries section 4 of the tasks and the tests 1.4, 1.5 (CAS cases) and 1.9.

The CAS adapter was on main, but no setting could turn it on. It also used the CAS `user` as the subject when no attribute was named. A CAS server can give a user name to another person, who would then sign in as the first one.

- An administrator creates a provider with the mode `cas` and the object `cas` with `serverURL` and `subjectAttribute`. Both are required. The server URL needs `https`.
- The subject is the value of the named attribute, never the CAS `user`. An answer with no such value, or with two, refuses the sign-in.
- The provider ID is bound to the server URL and to the attribute. A change of either is refused, because it would give other subjects.
- A CAS provider has no client ID, no client secret and no scopes. The API refuses them.
- The callback reads the `ticket`. The store refuses a used ticket. A server whose store keeps no used tickets makes no CAS method. The hourly prune now also removes expired used tickets; before, nothing called that prune.
- The requests to the CAS server go through the egress rules.
- A new authentication at a CAS server (`renew=true`) gives a fresh step, as the guide on console sign-in already says.
- A person who signs in through CAS gets the new principal source `cas`.
- The API refuses a CAS server URL that the egress rules refuse, for example `https://10.0.0.5/cas` or `https://localhost/cas`, with 400. The check at the connection stays.
- When the server cannot make the method of a stored provider, the start and the callback answer 502. The server writes a WARN line and a denied audit entry.
- The guide is `docs/guides/cas-sign-in.md`.

### For the security review

- `Begin.Method` is new. Only CAS may have a sign-in request with no nonce and no verifier, and it must have neither. Each other method still needs both. The plain OAuth exchange also refuses an empty verifier by itself.
- The nonce and the verifier are now an exact set for each method. A plain OAuth 2.0 request keeps a random nonce that it never sends, as on main, because the store refuses a verifier with no nonce. SAML, LDAP, header, password and passkey start no request.
- `autoCreate` defaults to true, as for the other modes.
- `ProviderAdminConfig.Egress` is new. Its zero value lets only a public address pass.
- `WithSignInLoopbackForTests` lets a test reach a CAS server on loopback. No flag and no setting reaches it.

### Findings of the first security review, fixed here

| Finding | Fix |
| --- | --- |
| The error of a failed validation request, and its log line, held the ticket and the state | The method drops the URL and the text of the answer from its errors. The service also drops the URL of a request from the log line. |
| The API stored a CAS server URL that no sign-in could use, and the start then answered 500 | 400 at the create and the change, and 502 with a log line and an audit entry at the start |
| The check of the nonce and the verifier was weaker than its text | An exact set for each method. The OpenID Connect client also refuses an empty verifier. |
| A subject with outer spaces was trimmed | It is refused |

### Differences that task 0.1 found

- `PruneTickets` had no caller on main. The change did not state it.
- The store and the domain check required a client ID and a client secret for each provider. Both are now for `oidc` and `oauth` only.
- The settings are plain fields on the provider types, not a new exported type. The SDK surface check refuses a new exported type in `pkg/session`.
- Task 1.5 is split: this part has the CAS cases. The header cases are the new task 1.5a in part 3.

### Scenarios, tests and the failure on main

| Scenario | Test | Before the change |
| --- | --- | --- |
| Provider without a subject attribute | `TestValidateCASProviders`, `TestCASProviderRequests` | Does not compile: the CAS fields do not exist |
| Adapter without a subject attribute | `TestNewRefusesACASConfigWithoutASubjectAttribute` | `New() = <nil>, want ErrConfig` |
| Sign-in with the attribute | `TestCASCallbackRefusals/a_valid_ticket` | `create the CAS provider = 400 {...}, want 201` |
| CAS answer without the subject attribute | `TestCASCallbackRefusals/no_subject_attribute` | `create the CAS provider = 400 {...}, want 201` |
| CAS ticket replay | `TestCASCallbackRefusals/a_used_ticket` | `create the CAS provider = 400 {...}, want 201` |
| OAuth state replay | `TestSignInCallbackWorksOnce` | Exists and passes on main |
| No ticket in an error | `TestFinishErrorHoldsNoTicket`, `TestParseErrorQuotesNoAnswer` | See the mutants below |
| No ticket in the log | `TestMethodErrorLogHoldsNoRequestURL` | See the mutants below |
| Server URL that the egress rules refuse | `TestProviderAdminRefusesACASServerAddress`, `TestProviderServiceRefusesACASServerOnLoopback`, `TestProviderAdminDisablesARefusedCASServer` | See the mutants below |
| Provider that cannot start | `TestSignInProviderThatCannotStart` | See the mutants below |
| Fresh step from CAS | `TestFreshStepStoredProviders` | `check = this change needs a fresh step with a factor, and this person has no factor; ..., want nil` for the mode `cas` |

### Guards removed for a test

Each row is one temporary edit. The named test failed each time, and the code was restored.

| Guard removed | Test that fails |
| --- | --- |
| Adapter accepts an empty attribute | `TestNewRefusesACASConfigWithoutASubjectAttribute` |
| Subject falls back to the CAS user | `TestNewRefusesACASConfigWithoutASubjectAttribute` |
| Settings accept an empty attribute | `TestValidateCASProviders` |
| Settings accept `http` | `TestValidateCASProviders` |
| Settings accept a client of a CAS provider | `TestValidateCASProviders` |
| Settings accept CAS fields in the mode `oidc` | `TestValidateCASProviders` |
| Attribute left out of the binding | `TestCASProviderRequests` |
| Server URL left out of the binding | `TestCASProviderRequests` |
| A client secret for a CAS provider is accepted | `TestCASProviderRequests` |
| Session layer binds with no check | `TestBindProvidersRefusesACASProviderThatIsNotValid` |
| Ticket not read | `TestCASCallbackRefusals` |
| Used ticket not refused | `TestCASCallbackRefusals` |
| Fresh not kept for CAS | `TestCASCallbackRefusals` |
| OIDC request with no nonce | `TestBeginRequestProofFitsTheMethod` |
| Plain exchange with no verifier | `TestPlainFinishRefusesNoVerifier` |
| No egress rules for CAS | `TestStoredProvidersCASEgress` |
| No ticket store accepted | `TestStoredProvidersCASNeedsTickets` |
| Used tickets never pruned | `TestPruneUsedTicketsOnce` |

Guards of the fixes after the first security review:

| Guard removed | Test that fails |
| --- | --- |
| Error of the request keeps the URL | `TestFinishErrorHoldsNoTicket` |
| Log line keeps the URL | `TestMethodErrorLogHoldsNoRequestURL` |
| Token error quotes the answer | `TestParseErrorQuotesNoAnswer` |
| Decode error quotes the answer | `TestParseErrorQuotesNoAnswer` |
| Address check at create | `TestProviderAdminRefusesACASServerAddress` |
| Address check at change | `TestProviderAdminRefusesACASServerAddress` |
| Production wiring allows loopback | `TestProviderServiceRefusesACASServerOnLoopback` |
| Build failure has no class | `TestStoredProvidersCASEgress` |
| Build failure is a 500 | `TestSignInProviderThatCannotStart` |
| Build failure has no entry | `TestSignInProviderThatCannotStart` |
| Client methods need one of the two | `TestBeginRequestProofFitsTheMethod` |
| Client methods need no verifier | `TestBeginRequestProofFitsTheMethod` |
| CAS can have a nonce | `TestBeginRequestProofFitsTheMethod` |
| CAS can have a verifier | `TestBeginRequestProofFitsTheMethod` |
| Another method starts a request | `TestBeginRequestProofFitsTheMethod` |
| OIDC finish without a verifier | `TestFinishRefusesNoVerifier` |
| Subject is not checked for outer spaces | `TestFinishRefusesASubjectWithOuterSpaces` |
| Subject is trimmed | `TestFinishRefusesASubjectWithOuterSpaces` |

### Open question for the owner

No setting allows a private address range for the CAS server. The egress rules refuse private addresses, so a CAS server must have a public address. A setting for it is a product decision, so this change adds none.

## Use of AI tools

- Tool: Claude Code
- Parts it wrote: the code, the tests, the documentation and this text

## Checklist

- [ ] I understand all of this change and can explain it without the help of a tool.
- [x] Each commit is signed off (`git commit -s`).
- [ ] `make check` passes with zero findings. The output is below.
- [ ] A change to an endpoint passes `make e2e`.
- [x] A change that a user can see has its page in the user documentation.

## Output of `make check`

`make check` was not run as a whole.

`make test-changed` ran at b4f5301. It **failed** in three steps:

```text
test-changed: failed: golangci-lint, nilaway, go test

golangci-lint   level=error msg="Timeout exceeded: try increasing it by passing --timeout option"
                The same packages again with a longer limit: 0 issues.
nilaway         3 possible nil panics, all in tests: pkg/session/providercas_test.go:81 and :227,
                pkg/session/service_test.go:675
go test         --- FAIL: TestQueryReadsNameDeclaredQueries/server
                signin.go:596:12: Get("ticket") reads a name that no label of the package declares
```

All other packages passed in that run, for example:

```text
ok  	opendustpan.org/opendustpan/internal/api/server	333.933s
ok  	opendustpan.org/opendustpan/internal/servertest	70.337s
ok  	opendustpan.org/opendustpan/internal/store/postgres	1573.053s
ok  	opendustpan.org/opendustpan/internal/store/sqlite	861.090s
ok  	opendustpan.org/opendustpan/pkg/session	5.494s
```

0df1c03 fixes the nil findings and the failed test. It changes test files only. Results at 0df1c03:

```text
go test ./pkg/dustpan (complete)     ok  116.336s
go test ./pkg/session                ok  1.449s
golangci-lint run ./pkg/session/... ./pkg/dustpan    0 issues.
make nilaway (9 packages: pkg/session, casauth, signinsvc, oauth, api/server, pkg/dustpan, store/codec, sqlite, postgres)
nilaway: 1 of 1 groups passed
```

These checks ran before the last merge of the branch below, at 1ae4358:

```text
go run ./cmd/sdksurface     exit 0
sqlc diff                   clean
make openspec-validate      Totals: 338 passed, 0 failed (338 items)
make docs-lint              ok
make nolint-check           ok
make files-check            ok
```

**Not run, left to CI:** each `-race` run, nilaway on the whole repository, govulncheck, semgrep, trivy, trufflehog, the license check and the e2e suite. The e2e step of a CAS sign-in comes with part 4.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
