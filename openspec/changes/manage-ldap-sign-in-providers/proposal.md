---
version: 8
---

Issue: #2950, #2951, #2969.

## Why

**Persona: site administrator.** A site administrator manages sign-in providers for an installation. The API makes and changes OpenID Connect and OAuth 2.0 providers. It shows the one static LDAP provider, but it cannot make or change an LDAP provider. An operator who moves the static provider to another directory URL has no route to do so: the start is refused, and the only ways out are the old URL or a new provider ID.

The user path this change must make work:

1. **Server start.** The operator sets the static LDAP provider with flags or `DUSTPAN_LDAP_*` variables and starts the server. Main records the ID and the URL at the first start and refuses a later start with another URL. This change makes the error name the procedure: start without the LDAP flags or with the old URL, call the rebind route, start with the new URL.
2. **API.** The site administrator creates, reads, changes, disables and deletes stored providers of the mode `ldap` on `/api/server/sign-in-providers`, the resource that main has. A change cannot move the URL. The provider names an environment variable or a file for the bind password.
3. **CLI.** A person signs in with LDAP through a stored provider, gets a session, makes an access token and runs the real CLI with it.
4. **Console.** This change adds no console page. The console change of this milestone shows the providers.
5. **Docs page.** The site administrator follows the LDAP provider guide to configure a provider, to rebind a directory, and to disable or delete a provider.
6. **E2e.** The step starts a real LDAP directory, manages a provider with the access token of a site administrator, signs in through POST /api/dustpan/v1/sign-in/providers/{provider}/password, runs the Pulumi CLI and OpenTofu with a personal token, and restarts with a changed URL.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A caller without the action `server:manage-sign-in` changes a provider. | 403 that names the action. | `GET /api/server/sign-in-providers` |
| Create of a stored provider with the ID of the static provider. | 409 that says that the provider comes from the configuration of the server. | `GET /api/server/sign-in-providers` |
| Create with a subject attribute other than `entryUUID` or `objectGUID`. | 400 that names the two accepted values. | `POST /api/server/sign-in-providers` with `entryUUID` |
| Create with a URL to a loopback address. | 400 that names the address and says that no setting opens it. | `POST /api/server/sign-in-providers` with the address of the directory |
| Create with an `ldap://` URL and no StartTLS while plain connections are off, missing or not valid. | 400 that names the address and the installation setting that allows plain connections. | `GET /api/dustpan/v1/settings` |
| Change of the directory URL. | 409 that says that the URL changes only through the rebind route. | `POST /api/server/sign-in-providers/{id}/rebind` |
| Delete of a provider while principals have its subject. | 409 that says to disable the provider (exists on main). | `PATCH /api/server/sign-in-providers/{id}` with `"enabled": false` |
| Start with the static provider ID and another directory URL. | The server refuses to start. The error names the ID, the old URL, the new URL and the three steps of the procedure. | `POST /api/server/sign-in-providers/{id}/rebind` |
| Start with a static provider ID that has principals but no recorded URL. | The server refuses to start. The error names the ID, the lost record and the procedure without the LDAP flags. | `POST /api/server/sign-in-providers/{id}/rebind` |

Evidence for the claims above:

- The resource exists with GET, POST, PATCH and DELETE. Proof: internal/api/server/providers.go:34-35 and :155 (signInProviderRoutes)
- `ProviderConfig` refuses a stored provider of the mode `ldap`. Proof: pkg/session/providerconfig.go:180: case ModeSAML, ModeCAS, ModeLDAP, ModeHeader:
- The mode CHECK of the table `sign_in_providers` accepts `oidc` and `oauth` only. Proof: the constraint `sign_in_providers_mode_check` in internal/store/postgres/migrations/0168_baseline.sql
- The start error of a changed URL names no route. Proof: pkg/session/provider.go:197 (directoryChangedError.Error)

## What Changes

- The mode `ldap` on the existing resource `/api/server/sign-in-providers`: create, read, change, disable and delete of stored LDAP providers, with the actions, the fresh step and the audit entries that the resource has
- A PATCH refuses a URL change. Only the rebind route changes the URL
- Route POST /api/server/sign-in-providers/{id}/rebind beside the resource. It needs the action `server:manage-sign-in`, a fresh authentication when the setting `freshAuthEnabled` is on, and a reason. It checks the new URL, ends the sessions of the provider and writes an audit entry
- Provider record holds the TLS mode (ldaps or StartTLS) and an optional CA bundle reference
- Bind password by reference to an operator allowlist of environment variables or files, never returned and never logged. The server reads and clears each allowlisted variable at the start. It reads an allowlisted file at each sign-in
- Private address ranges for a stored provider only from a start flag of the operator. The API shows them and cannot set them (provisional, see "Open questions")
- The start error of a changed static URL names the rebind procedure
- A start with a static provider ID that has principals and no recorded URL is refused

Out of scope:

- SAML, CAS, OAuth 2.0 and trusted-header providers
- SCIM and directory sync workers
- MFA, session policy and token policy
- A bind password set through the API
- A route to read or write a group mapping
- The console page for providers
- The installation setting for plain connections (owned by its own change)

Depends on:

- ldap-sign-in (archived, on main)
- one-membership-function-identity-provider (archived, on main)

## Usability

Where the path still costs the person time or surprises them:

- The administrator finds the static ID rule, the rebind procedure and the delete rule in the guide.
- A rebind of a static provider needs two starts. The start error names each step, so the operator does not need the guide.
- A new value of an allowlisted variable applies only after a restart. A new value of a file applies at the next sign-in.
- The console shows no provider page until its own change lands.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The resource `/api/server/sign-in-providers` lists, reads, creates, changes and deletes providers. Reads need `server:read-tokens` and changes need `server:manage-sign-in`. (`internal/api/server/providers.go:155 (signInProviderRoutes)`)
- Each change of a provider asks for a fresh authentication when `freshAuthEnabled` is on. (`internal/api/server/freshness.go:233 (checkFreshAuth)`)
- ModeLDAP is a provider mode that Validate refuses for a stored provider. (`pkg/session/provideroauth.go:28`, `pkg/session/providerconfig.go:180`)
- The API refuses a change of a static provider ID with 409. (`pkg/session/provideradmin.go:21 (ErrProviderStatic)`)
- A delete is refused with 409 while a principal, also a deleted one, has a subject of the provider. (`pkg/session/providerconfig.go:31 (ErrProviderInUse)`, `internal/store/postgres/providers.go:293 (DeleteProviderConfig)`)
- A disable ends each session of the provider in the same transaction. (`pkg/session/providerconfig.go (DisableProviderConfig)`)
- **Done: the static directory binding.** The first start records the directory URL of the static provider ID, and a later start with another URL is refused. The record of an ID stays when a provider is deleted. (`pkg/session/provider.go:116 (BindProviders)`, `pkg/dustpan/signin.go (bindSignInProviders)`, test `TestStartRefusesAnotherLDAPDirectory` in `pkg/dustpan/signin_test.go`)
- **Done: LDAP group claims change memberships.** A sign-in applies the groups through the one membership function with the source `ldap`, under the protected-group rules, and counts the removals. A provider with no mapping changes no membership. (`internal/signinsvc/service.go:633 (applyGroups)`, `internal/store/groupclaims/groupclaims.go:250 (ApplyGroupClaims)`, e2e `TestLDAPGroupClaims`)
- **Done: the guards of the LDAP adapter.** Egress, certificate checks, no referrals, no empty password, bounds of the user name, 10 second limits, the limit of 1000 groups and the refusal of a disabled person. (`internal/ldapauth/method.go`, `internal/ldapauth/conn.go`)
- The egress rules refuse a loopback address, also inside an allowed range. Only a test option opens it. (`pkg/egress/egress.go:167 (neverOpened)`, `pkg/dustpan/ldap.go (WithLDAPLoopbackForTests)`)
- The static provider reads and clears `DUSTPAN_LDAP_BIND_PASSWORD` at the start. It reads the file of `DUSTPAN_LDAP_BIND_PASSWORD_FILE` one time, at the start. (`cmd/opendustpan/ldap.go (ldapProviders)`)
- The operator sets the private ranges of the static provider with `--ldap-allowed-ranges`, and the provider list shows them. (`internal/api/server/passwordsignin.go`)
- The static provider accepts only `entryUUID` and `objectGUID` as the subject attribute. (`internal/ldapauth/config.go (ParseSubject)`, from the pull request that makes version 8 of this change)

## Owner decisions that apply

The project owner approved these decisions on 13 Nov 2026 ("these are all approved as written"). They bind this change. Each is quoted as written.

- **Owner decision, 13 Nov 2026 (queue P20)**, Item 18: #2915 subject sources that can change: "(i) refuse mutable subject sources (CAS needs an attribute, no plain header mode, LDAP entryUUID/objectGUID only, OAuth `sub` only). Reason: Entra, Okta and Kubernetes guidance; no users, so it costs nothing now and can be loosened later. ADR 321 (owner-accepted) text waits for the owner; ADR 70 d22 (owner) is kept."

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 17: Every feature has a REST API, authorization and policy** (not owner-tagged).

- Decisions that apply: the ADR as a whole.
- Changed by: ADR 30 changes; ADR 210 extends; ADR 222 changes; ADR 224 changes; ADR 266 extends; ADR 305 extends; ADR 326 extends. Chain to the end: ADR 30, ADR 210, ADR 222, ADR 224, ADR 266, ADR 305, ADR 326, ADR 35, ADR 38, ADR 39, ADR 41, ADR 42, ADR 151, ADR 218, ADR 248, ADR 281, ADR 247, ADR 286, ADR 335, ADR 351, ADR 354, ADR 411, ADR 241, ADR 313, ADR 317, ADR 342, ADR 353, ADR 377, ADR 395, ADR 272, ADR 48, ADR 70, ADR 212, ADR 237, ADR 238, ADR 245, ADR 60, ADR 103, ADR 146, ADR 240, ADR 352, ADR 253, ADR 154, ADR 217, ADR 220, ADR 384, ADR 420, ADR 340, ADR 402, ADR 406, ADR 417, ADR 418, ADR 343, ADR 319, ADR 375, ADR 381, ADR 365, ADR 364, ADR 430, ADR 72, ADR 142, ADR 216, ADR 227, ADR 306, ADR 320, ADR 321, ADR 332, ADR 369, ADR 372, ADR 388, ADR 403, ADR 232, ADR 235, ADR 301, ADR 373, ADR 385, ADR 252, ADR 285, ADR 324, ADR 315, ADR 356, ADR 387, ADR 295, ADR 425, ADR 63, ADR 64, ADR 65, ADR 68, ADR 126, ADR 334, ADR 110, ADR 128, ADR 138, ADR 141, ADR 148, ADR 190, ADR 213, ADR 225, ADR 401, ADR 149, ADR 262, ADR 297, ADR 389, ADR 273, ADR 363, ADR 393, ADR 394, ADR 426, ADR 409, ADR 396, ADR 421, ADR 423, ADR 73, ADR 75, ADR 166, ADR 249, ADR 280, ADR 298, ADR 407, ADR 339, ADR 390, ADR 397, ADR 376, ADR 370, ADR 378, ADR 288, ADR 431, ADR 312, ADR 333, ADR 124, ADR 408, ADR 129, ADR 380, ADR 308, ADR 299, ADR 300, ADR 344, ADR 244, ADR 265, ADR 267, ADR 271, ADR 309, ADR 405, ADR 428, ADR 391, ADR 433, ADR 410, ADR 322, ADR 302, ADR 337, ADR 412, ADR 413, ADR 360, ADR 328, ADR 359, ADR 368, ADR 307, ADR 310, ADR 338, ADR 303, ADR 336, ADR 374, ADR 424, ADR 325, ADR 362.
- Current rule: this ADR, with ADR 30, 210, 222, 224, 266, 305, 326.
- Quote: "Each feature that OpenDustpan ships has a"
- Effect: The mode `ldap` joins the documented resource `/api/server/sign-in-providers`, with its declared actions and audit entries. Rebind is one new route beside it.
- Conflict: none.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 11 (changed), 12 (extended), 14 (extended), 18 (current), 21 (extended), 22 (extended).
- Changed by: ADR 142 changes decision 26; ADR 142 extends decision 13; ADR 210 changes; ADR 216 changes decisions 11, 23, 24 and 28; ADR 222 extends decisions 16, 17 and 23; ADR 227 extends decisions 16, 17 and 23; ADR 245 changes decisions 26 and 27; ADR 306 changes decisions 24, 25 and 26; ADR 306 extends decision 21; ADR 320 extends decision 12; ADR 321 extends decision 19; ADR 332 extends decisions 12, 14, 16 and 22; ADR 354 changes decision 13; ADR 369 changes decision 9; ADR 372 changes; ADR 388 changes decision 6; ADR 403 extends decision 24. Chain to the end: ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 372, ADR 388, ADR 403, ADR 149, ADR 297, ADR 247, ADR 286, ADR 273, ADR 393, ADR 407, ADR 335, ADR 351, ADR 411, ADR 301, ADR 339, ADR 373, ADR 385, ADR 390, ADR 295, ADR 425, ADR 397, ADR 376, ADR 402, ADR 406, ADR 370, ADR 378, ADR 333, ADR 420, ADR 391, ADR 409, ADR 412, ADR 413, ADR 377, ADR 395, ADR 417, ADR 418, ADR 431, ADR 394, ADR 426, ADR 424, ADR 410, ADR 433.
- Current rule: this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369, 372, 388, 403.
- Quote: "Each change raises an alert."
- Quote: "Each membership records its source."
- Quote: "The identity provider cannot add a member to a protected group."
- Quote: "Decisions 13 to 17 and 19 to 21 apply in the same way to a SCIM change and to a group claim at sign-in."
- Effect: Main applies LDAP group claims under the protected-group and alert rules and counts the removals. A stored provider uses the same path.
- Conflict: none.

**ADR 292: Plain LDAP and SMTP connections are refused unless an operator opts in** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 2 (current), 3 (current), 4 (current), 5 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The server refuses an LDAP connection and an SMTP connection that has no TLS, except to a loopback address. (owner)"
- Quote: "An installation can allow plain connections with one setting. The setting is off by default. (owner)"
- Effect: Stored and static providers refuse plain connections by default and read the same installation setting. A missing or not valid value counts as off. Certificate checks stay. The exception for a loopback address in decision 1 is about TLS only. The egress rules of ADR 321 decision 1 refuse the loopback address itself.
- Conflict: none.

**ADR 321: LDAP, SAML, CAS, OAuth 2.0 groups and trusted-header sign-in** (owner-tagged: decision 7, 8).

- Decisions that apply: 1 (current), 5 (narrowed by ADR 397 decision 4), 7 (current for LDAP), 8 (current), 9 (current).
- Changed by: ADR 332 changes decisions 19, 30, 33 and 38; ADR 332 extends decisions 13, 14, 15 and 22; ADR 397 changes decision 29; ADR 397 changes decision 36; ADR 397 extends decision 7. Chain to the end: ADR 332, ADR 397, ADR 376.
- Current rule: this ADR, with ADR 332, 397.
- Quote: "So a provider setting cannot reach an address that the egress rules refuse."
- Quote: "TLS (owner, ADR 292). `ldaps://` or StartTLS, with certificate checks and an optional CA bundle. A connection with no TLS follows ADR 292."
- Quote: "The service account password (owner, ADR 63). It is a sensitive setting. It comes only from an environment variable or a `*_FILE` file (ADR 63 decision 4), and no log or audit entry shows it (decision 6)."
- Effect: The provider names an allowlisted variable or file for the password, with TLS and CA bundle fields. The egress rules of decision 1 refuse a loopback URL. The limits of decision 9 apply.
- Conflict: none. Decision 5 is a PM decision that also allows an attribute that the administrator names. ADR 397 decision 4 is later and owner-tagged, and it allows two attributes only. The "Changes" list of ADR 397 does not name decision 5.

**ADR 385: A fresh step is opt-in** (owner-tagged: decisions 1, 2, 3, 5, 8).

- Decisions that apply: 1 (current), 2 (changed), 3 (current).
- Changed by: ADR 431 changes decision 2. Chain to the end: ADR 431.
- Current rule: this ADR, with ADR 431.
- Quote: "When the setting is off, the server asks a person for no fresh authentication."
- Effect: Rebind asks for a fresh authentication only when `freshAuthEnabled` is on, as each other change of a provider does.
- Conflict: none.

**ADR 397: Sign-in subjects never change, and the trusted header has no plain mode** (owner-tagged: decisions 1, 2, 3, 4, 6).

- Decisions that apply: 4 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The subject of an LDAP provider is `entryUUID` or `objectGUID`."
- Effect: The static provider and each stored provider accept these two attributes only. The error names both.
- Conflict: none.

## Open questions

Two questions wait for the project owner. The change holds a provisional answer for each. No lane starts on this change until the owner answers and this section reads "none".

1. **Delete and disable of an LDAP provider (the project owner decides).** Provisional answer: the rule that main has for each stored provider. A delete is refused with 409 while principals have a subject of the provider, and a disable ends the sessions. Another answer is a delete that ends the sessions and removes the grants.
2. **Private address ranges of a stored provider (the project owner decides).** Provisional answer: the ranges come only from a start flag of the operator, and the API shows them. Another answer is a field of the provider that a site administrator sets.

Questions considered and answered:

- Which subject sources may an LDAP provider use? Only `entryUUID` and `objectGUID`. ADR 397 decision 4 (owner) records it, for the static provider and for stored providers.
- Is there a new resource for LDAP providers? No. The mode `ldap` joins `/api/server/sign-in-providers`, because each other mode of a stored provider is there.
- May the API set the bind password? No. ADR 321 decision 8 (owner) allows only an environment variable or a file.
- When does the server read the bind password? It reads and clears an allowlisted variable at the start, as main does for `DUSTPAN_LDAP_BIND_PASSWORD`, so no child process gets it. It reads an allowlisted file at each sign-in, so a new password needs no restart.
- Can a PATCH move a provider to another directory? No. The stable provider ID keys subjects and grants, so a URL change goes only through rebind.
- How does an operator move the static provider? Start without the LDAP flags or with the old URL, call rebind, start with the new URL. A server that refuses to start serves no route, so the error names each step.
- What replaces the start marker for a lost record? The principals. A missing record while principals have the subject prefix of the ID refuses the start. A marker in the same database can be lost with the record.
- Can a deleted ID come back? Main keeps the record of the directory URL of a deleted ID. So a create with that ID and another URL answers 409, and a create with the same URL works. No principal has the ID then, because the delete was refused with principals.
- Do LDAP group claims change memberships? Yes, on main, only through the one membership function with source ldap (ADR 70 decisions 14 and 18). Removals are counted (ADR 70 decision 21).
- Are plain connections allowed? Only by the installation setting of ADR 292 decisions 2 to 5. The check runs at write time and at each sign-in.
- May a provider use a loopback URL? No. The egress rules refuse it outside tests, so a create with a loopback URL is refused and not stored.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
