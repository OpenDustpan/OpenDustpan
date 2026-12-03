---
version: 10
---

Issue: #3373.

Roadmap: `docs/roadmap.md:183` (IP allowlists).

This change is one part of the split of the first version of `ip-allowlists` (a task list that was too large for one run). The parts, in dependency order: `ip-allowlists` (switch and tests of main), `ip-allowlists-list-limit`, `ip-allowlists-audit-append`, `ip-allowlists-lock-record`, `ip-allowlists-namespace-key`, `ip-allowlists-namespace-view`, `ip-allowlists-docs-e2e`. Each part lists its own tasks and its own requirements. The sibling change `ip-allowlists-token-lists` depends on the last part.

## Why

**Persona: site administrator.** A site administrator shares one installation between people and CI pipelines and limits console sign-in and CLI access by network address. This part of the change gives the administrator one switch for the lists, and it adds the tests that show the deny rules of main.

The user path this part must make work:

1. **API.** Turn the feature on with `PATCH /api/dustpan/v1/settings` (the setting `ipAllowlist.enabled`). The setting alone turns the lists on.
2. **CLI.** Start the server with `--ip-allowlists=false` to lock the switch off, or `--ip-allowlists=true` to lock it on. Read the lock from `GET /api/dustpan/v1/settings`.
3. **Console.** Sign in from a denied address and read the 403 reason.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Console sign-in or token request from an address outside an opted-in list. | 403 with error code access.ip-not-allowed that names the scope that refused. | `GET /api/dustpan/v1/settings` |
| Change of the switch while the option locks it. | 409 that names the key and says the key is locked. | `GET /api/dustpan/v1/settings` |
| Refresh of a console session from an address outside an opted-in list. | 403 with error code access.ip-not-allowed. The refresh cookie does not renew the session. | `GET /api/dustpan/v1/settings` |

Evidence for the claims above:

- An e2e file for IP allowlists exists. Proof: e2e/ipallow_test.go
- A guide for IP allowlists exists. Proof: (read only) `docs/guides/ip-allowlists.md`

## What Changes

- Open in this part: one switch. The setting `ipAllowlist.enabled` alone turns the namespace and token lists on. The option `--ip-allowlists` stays as a static lock (owner decision 9, ADR 219 decisions 1 and 3). The gate is always built and reads one function. A lock to off writes a WARN log line and an audit entry in the `@server` scope at each start (ADR 219 decision 4). The admin access report lists the lock when the change that builds the report lands (see the ADR check).
- Open in this part: a test that a refresh of a console session passes the list check, and a table through the HTTP handler for "deny when any list denies".
- Done on main: the installation flag and list keys, the CIDR checks, the error code, the installation check before the credential, the denial audit entry, the docs page and the e2e step.

Out of scope (own changes, in dependency order):

- `ip-allowlists-list-limit`: the byte limit of 4096.
- `ip-allowlists-audit-append`: the audit port that writes an entry only when the newest entry differs.
- `ip-allowlists-lock-record`: the lock entry of each namespace.
- `ip-allowlists-namespace-key`: the namespace list as a key of the settings resource.
- `ip-allowlists-namespace-view`: the view of the namespace list.
- `ip-allowlists-docs-e2e`: the docs page and the e2e step for the whole feature.
- The own list of an access token: `ip-allowlists-token-lists`.
- The admin access report (ADR 70 decision 29): a separate change, issue #4571 "Build the admin access report (ADR 70 decision 29)".
- New sign-in methods, token lifetime and expiry email, mTLS client certificate handling.

Depends on:

- add-one-generic-settings-api

## Usability

- An administrator finds the refusing scope from the 403 body without reading logs.
- An administrator sees `locked: true` and `source: static` on the switch and does not need the server command line to learn why the setting does not change.

## Done on main

Tasks 1.1 to 4.2 of version 7 are on main. The builder lane that checked them reported 8 guard mutants killed: the installation step dropped, a bad stored list opens, a failed read opens, the limit 64 changed to 65, `Contains` always true, an IPv4-mapped address not unmapped, an unavailable decision opens, and a probe check that uses the decoded path only. The lane report is not in the repository, so task 0.1 runs each mutant again. The tests below are on main at the head of this branch.

| Done task | Evidence on main |
| --- | --- |
| 1.1 denied sign-in and denied token | `TestDenyConsoleSignInOutsideList` (`pkg/dustpan/ipallow_deny_test.go:19`), `TestDenyTokenOutsideList` (`pkg/dustpan/ipallow_deny_test.go:32`) |
| 1.2 invalid CIDR on `PATCH` | `TestInvalidCidrRefused` (`pkg/dustpan/ipallow_cidr_test.go:16`), `TestTooManyCidrsRefused` (`pkg/dustpan/ipallow_cidr_test.go:65`) |
| 1.3 spoofed proxy header | `TestRecordedAddressIgnoresUntrustedHeader` (`pkg/dustpan/ipallow_proxy_test.go:18`) |
| 1.4 any list denies | `TestDenyAnyListDenies` (`pkg/dustpan/ipallow_deny_internal_test.go:44`). It drives the checker with a namespace list that no production caller passes (see "What main lacks") |
| 2.0 error code | (read only) `internal/errcode/catalog_ipallowlist.go`, (read only) `internal/errcode/testdata/catalog/ip-allowlist.txt`, `TestParseListMaxEntries` (`pkg/ipallow/list_test.go:117`) |
| 2.1 flag and list keys | (read only) `pkg/ipallow/settings.go`, lines 13 and 16, `TestInstallationListReducesSecurity` (`pkg/ipallow/settings_test.go:13`) |
| 2.2 checker on the request path | `admit` (`pkg/dustpan/ipallow.go:470`), `TestAllowlistGateFailsClosed` (`pkg/dustpan/ipallow_deny_internal_test.go:223`), `TestAdmitAnswersUnavailableForAStoppedDatabase` (`pkg/dustpan/ipallow_deny_internal_test.go:375`), `TestAllowlistRequestSkipsProbes` (`pkg/dustpan/ipallow_deny_internal_test.go:98`), `TestAllowlistRefusalWritesAuditEntry` (`pkg/dustpan/ipallow_deny_internal_test.go:415`), `TestContains` (`pkg/ipallow/list_test.go:137`, row "mapped ipv4 in a v4 list") |
| 2.3 docs page | (read only) `docs/guides/ip-allowlists.md`, `TestE2EIPAllowlistsDocsPage` (`e2e/ip_allowlists_docs_test.go:23`) |
| 3.1 generated files | `internal/api/apidesc/openapi.json` and the clients on main |
| 4.2 e2e with the real CLIs | `TestIPAllowlists` (`e2e/ipallow_test.go:26`) |

The three open tasks of version 7 (4.1, 4.3 and 4.4) are tasks 5.1, 5.2 and 5.3 in the task list of this change. That list keeps only open tasks.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- A test covers the installation grant for allowlists. (`pkg/dustpan/ipallow_access_test.go:245 (TestIPAllowlistNeedsInstallationGrant)`)
- A list holds at most 64 distinct prefixes, and an entry that does not parse gives an error that wraps `ErrInvalidList`. (`pkg/ipallow/list.go:47 (ParseList)`, `pkg/ipallow/list.go:18 (MaxEntries)`)
- A refused address maps to the error code access.ip-not-allowed. (`internal/errcode/errcode.go:81 (the ErrAddressNotAllowed case of Forbidden)`)
- A write of a list with an invalid entry is classified by the handler of the namespace list route. (`internal/api/server/ip_allowlist.go:230 (classifyIPAllowlist)`)
- The namespace list is read and changed with `GET`, `PUT` and `DELETE` on one route. Each route needs `namespace:manage-ip-allowlist`, and `PUT` and `DELETE` need a fresh sign-in through `h.fresh`. (`internal/api/server/ip_allowlist.go:27 (ipAllowlistPath)`, `internal/api/server/ip_allowlist.go:105 (ipAllowlistRoutes)`)
- The namespace list is enforced by an authorizer decorator, after authentication, and only when the server option `--ip-allowlists` is on. (`pkg/ipallow/gate.go:39 (Gate.Authorize)`, `pkg/dustpan/area_ipallow.go:30 (WithIPAllowlists)`)
- The installation list is enforced before the credential is read, when the setting `ipAllowlist.enabled` is `true`. (`pkg/dustpan/ipallow.go:470 (admit)`, `pkg/dustpan/ipallow.go:160 (checker)`)
- A request is checked when it has an `Authorization` header, a path under a sign-in prefix, or the session, access or refresh cookie. (`pkg/dustpan/ipallow.go:230 (allowlistRequest)`, cookies at `pkg/dustpan/ipallow.go:247-253`)
- The feature is off until the option turns it on. (`pkg/dustpan/area_ipallow.go:23 (defaultIPAllowlistSettings)`)

## What main lacks

- The checker holds a namespace slot, but no production call fills it. Proof: the four calls of `newAllowChecker` outside tests pass `nil` for the namespace list (`pkg/dustpan/ipallow.go:178,200,221,224`). So "deny when any list denies" holds today across the checker (installation) and the authorizer decorator (namespace), not inside one checker.
- Two switches. The installation list follows the setting `ipAllowlist.enabled` (`pkg/dustpan/ipallow.go:169`). The namespace list follows the option `--ip-allowlists` (`pkg/dustpan/area_ipallow.go:31`). ADR 55 decision 8 names one feature switch. Owner decision 9 makes the setting that switch (task 2.1).
- No test sends a request with the refresh cookie only. Proof: `rg -n 'RefreshCookie' pkg/dustpan --glob '*_test.go'` prints nothing.
- No code writes the admin access report. Proof: `rg -n 'access report|AccessReport' pkg internal --glob '*.go'` prints nothing; `GLOSSARY.md:735` and ADR 70 decision 29 define the report and nothing implements it.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Changed by" chains and the "Current rule" are from `docs/adr/INDEX.md`.

**ADR 55: Sign-in and provisioning methods in milestone 4** (not owner-tagged).

- Decisions that apply: 8 (current), 11 (changed).
- Changed by: ADR 70 changes decisions 4, 9 and 11; ADR 285 changes decision 5; ADR 297 changes decision 9; ADR 301 extends decisions 6 and 7; ADR 301 extends decision 10; ADR 320 changes decisions 1 and 2; ADR 321 extends decision 1; ADR 321 extends decision 6; ADR 321 extends decision 7; ADR 321 extends decision 9. Chain to the end: ADR 70, ADR 285, ADR 297, ADR 301, ADR 320, ADR 321, ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 332, ADR 354, ADR 369, ADR 312, ADR 333, ADR 149, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 339, ADR 295, ADR 370.
- Current rule: this ADR, with ADR 70, 285, 297, 301, 320, 321.
- Quote (decision 8, `docs/adr/0055-sign-in-methods-in-milestone-4.md:89`): "IP allowlists are off by default, and each scope opts in."
- Quote: "An administrator of the installation turns the feature on first."
- Quote: "Then each scope opts in on its own: the installation, each namespace and each access token."
- Quote: "A scope that did not opt in has no list."
- Quote: "When the feature is on, each list applies to console sign-in and to requests with an access token."
- Quote (decision 11, line 104): "Each change writes an audit entry."
- Effect: The change follows decision 8 for off-by-default opt-in lists and decision 11 for an audit entry on each change. Decision 8 puts a list on each namespace and each token. Main has the namespace list on a legacy route. The new tasks of this change move it into the settings resource. The token list is in `ip-allowlists-token-lists`. Together the two changes do not narrow the spec.
- Conflict: none.

**ADR 297: Console sessions are sealed cookies, not stored sessions** (the owner set the direction on 31 October 2026).

- Changed by: ADR 301 extends decision 1; ADR 333 extends decision 4. Current rule: this ADR, with ADR 301, 333.
- Quote (`docs/adr/0297*.md:13`): "The server checks them from sealed cookies at each request and at each refresh, not from a stored session."
- Effect: The list check runs on each request to the refresh path before the router (`pkg/dustpan/ipallow.go:249`), so it also covers the handler when it is added.
- Conflict: none.

**ADR 219: A lock in the static layer can turn a feature off** (owner-tagged).

- Changed by: none (`docs/adr/INDEX.md`, row 219: "-"). Current rule: this ADR.
- Quote (decision 1): "The static layer can lock each declared switch to on or to off, also a security switch."
- Quote (decision 4): "A security switch is one of: the audit log, the hash chain, signed checkpoints, the MFA requirement, break-glass, revoke on removal, and the IP allowlist feature."
- Effect: The IP allowlist feature is one switch. Owner decision 9: the setting `ipAllowlist.enabled` alone turns the namespace and token lists on, and the option `--ip-allowlists` stays as a static lock.
- Conflict: none.

**ADR 70 decision 29 and GLOSSARY.md "admin access report"** (ADR 219 decision 4 names the report).

- Quote (ADR 219 decision 4): "the admin access report (ADR 70 decision 29) lists it."
- Effect: The admin access report does not exist on main. Proof: `rg -n 'access report|AccessReport' pkg internal --glob '*.go'` finds no handler, route, port or type; only `GLOSSARY.md:735` and ADR 70 decision 29 define it. This change builds no report. The issue #4571 "Build the admin access report (ADR 70 decision 29)" holds it. That change must list the IP allowlist lock (ADR 219 decision 4), and `ip-allowlists` is the first entry it must list. ADR 219 decision 4 does not change.
- Conflict: none. The task text of this change drops the clause "the admin access report lists it" and says when the report lists the lock.

## Owner decisions that apply

- **Decision 9 (owner)**: "The setting alone turns the namespace and token lists on; the static option stays as a lock." Task 2.1.

## Open questions

Open questions: none. The questions that this part considered:

- Which switch turns the lists on? Answered by owner decision 9.
- Does the admin access report list the lock now? The report does not exist (see "What main lacks"). The report lists the lock when the change that builds the report lands. The issue for that change names `ip-allowlists` as the first entry it must list. Ruling of the lead of the swarm, option A, 2026-12-01. ADR 219 decision 4 stays as it is.
- Does the server re-check an existing sealed-cookie console session on each request and on refresh? Main does (`pkg/dustpan/ipallow.go:247-253`). Task 1.1 tests it. Provisional (PM record under rule 88, not an owner decision): reason Google Cloud evaluates access levels on every request; escape hatch: turn the feature off in settings.

Drafted by the spec factory of the spec compiler, revised against main by the PM, and split by the PM on 2026-12-01.
