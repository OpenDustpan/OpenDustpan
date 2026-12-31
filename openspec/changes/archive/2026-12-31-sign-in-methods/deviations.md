# Historical deviations and replacement acceptance gate

Status: replacement gate evidence recorded and accepted for archive (owner decision, 31 December 2026).

## Historical deviation

The pre-queue security review required by task 5.2 was missed for five code
pull requests in this change: #5732, #6109, #6149, #6174 and #6175. The
retrospective review of those historical heads is recorded in the landing
evidence as BLOCKED; those verdicts do not claim the historical gate passed.
The corrective pulls #6531, #6533 and #6534 are on main. They do not replace
the missed historical process.

## Replacement acceptance gate

The owner accepted this replacement procedure on 31 December 2026:

1. Independent security review of the integrated implementation.
2. All six authentication methods through the real server binary, including
   CAS and trusted headers.
3. Negative cases and audit attribution on SQLite and PostgreSQL.
4. Multi-instance coverage.
5. Minimal anonymous health probes that read no sign-in provider.
6. Ordinary authenticated requests fail closed.

## Replacement gate evidence

The replacement gate was recorded for archive at the integrated head
`16d05e9ae21b6ab731a5a30817da944f87ea51b0` (main after #6542). No historical
review is backdated.

- **Independent security review.** An independent review of the integrated
  tree found no blocking defect in CAS or trusted-header subject handling,
  trusted-header JWT and proxy-list checks, header stripping, CAS ticket replay
  storage, or the ordinary header sign-in flow. It recorded one deferred ADR 321
  item and one availability design below. It ran targeted tests for
  `internal/api/server`, `internal/headerauth`, `internal/casauth`,
  `pkg/session` and the API description golden, and did not run full `make
  check` or the PostgreSQL/binary suites itself.
- **All six methods through the real binary, SQLite and PostgreSQL.** At
  `fca821731bab3bf845900573b788411a8a2d4adc` (merged as `16d05e9ae`), the
  focused real-binary command
  `E2E_SERVER=binary go test -race -json -count=1 -timeout 60m -tags e2e -run '^(TestSignInMatrix|TestCASSignIn|TestHeaderSignInRefusals|TestSignInProvidersUnavailable|TestSignInBinaryRefusals)$' ./e2e`
  exited 0 with **35 pass, 0 skip, 0 fail, 0 data races**. OIDC, LDAP,
  plain OAuth, CAS, trusted header and passkey each passed on SQLite and
  PostgreSQL, with no CAS or header skip.
- **Negative cases and audit attribution.** The same final-head binary run
  passed `TestCASSignIn`, `TestHeaderSignInRefusals` (5 token/peer cases per
  store), `TestSignInBinaryRefusals` (OIDC bad token and wrong state, OAuth
  missing `sub`) and `TestSignInProvidersUnavailable` (cold provider table
  failure, ordinary request 503, audit). `TestBinaryAgreement` passed 3
  tests on both stores on the same head.
- **Multi-instance coverage.** `E2E_INSTANCES=2 go test -race -json -count=1
  -timeout 30m -tags e2e -run '^TestSignInAcrossInstances$' ./e2e` exited 0
  with **1 pass, 0 skip, 0 fail, 0 data races** on the same final head. It
  covers cross-instance OIDC state, session, token, audit and tampered-cookie
  refusals on PostgreSQL.
- **Minimal anonymous probes.** The binary `TestSignInProvidersUnavailable`
  sends `/health/live` and `/health/ready` with no Authorization header (using
  `ServerAPIStatusBare`), requires 204 with an empty body for live and strict
  documented fields for ready, and restores the provider table before reading
  the audit. Probes read no provider.
- **Ordinary routes fail closed.** On the cold provider-unavailable path the
  binary test proves an ordinary authenticated request receives 503
  `sign-in.providers-unavailable` before its handler. The documented warm-cache
  behavior (last rules kept while the provider read fails, headers still
  stripped) was reviewed as a documented availability design and is not an
  authentication bypass.

## Deferred ADR 321 implementation item

ADR 321 decision 1 requires the egress client for OIDC and plain OAuth
network connections. The accepted ADR 321 Consequences clause defers moving
`internal/oauth` to the egress client until the groups claim ships. This change
does not ship OAuth group mapping, so the integrated review records the
OIDC/OAuth egress migration as a known deferred item under that accepted
sequencing clause, not a claim that it is already implemented. The follow-up
change that adds OAuth groups must complete that migration.
