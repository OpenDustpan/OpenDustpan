---
version: 12
---

Issue: #614, #621, #632.

## Why

**Persona: site administrator.** A site administrator shares an installation with many people and pipelines and must keep identity provider changes from granting sensitive access. The server must apply one rule to every source of identity provider groups and refuse adds to protected and closed groups.

The user path this change must make work:

1. **API.** Site administrator configures a sign-in provider and claim mapping through the API.
2. **E2e.** Person signs in and the server applies group claims through the one function.
3. **Docs page.** Administrator reads the protected-groups guide for the refusal behavior.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Group claim at sign-in names a protected or closed group. | Sign-in succeeds with no new membership. The audit entry names the refused group and the refusing rule. | `curl /api/dustpan/v1/capabilities` |

Evidence for the claims above:

- ADR 70 is accepted and holds the membership source, refusal, one-rule, and sensitive-action decisions. Proof: docs/adr/0070-act-as-reach-idp-groups-and-break-glass.md
- The membership function belongs in pkg/principal, which exists. Proof: pkg/principal
- The issue asks for one domain function that takes the source scim or claim and the provider or SCIM token ID. Proof: #614, #621, #632

## What Changes

- The existing one function `ApplyGroupClaims` (port in `pkg/principal/groupclaims.go`, rules in `internal/store/groupclaims/groupclaims.go`) applies the closed-group rule and the protected-group rule for the sources scim, claim and ldap. A closed group refuses the add. A protected group refuses the add. The server derives "protected" from the reach of the group with `access.ProtectedGroups`, and an error of that check counts as protected. A refused add goes into `GroupClaimResult.Refused` with one audit entry that names the rule. This change adds no second membership function.
- Source and provider or token ID recorded on each added membership with audit entries in one transaction. An audit failure ends the change with no row.
- At sign-in, a refused add from a group claim gives a sign-in without that membership. The sign-in service on main already does this when the function refuses.
- The protected-groups guide says that the server now applies the rule.

Out of scope:

- SCIM adapter and sign-in claim adapters themselves.
- The parts that need data or adapters that are not on main. The section "Moved to other changes" lists each one and its new owner.
- Group trust switch and full sync settings themselves, and the exceptions that they make: the trusted add, the full-sync add, closed-plus-trusted and closed-plus-full-sync. The change let-group-trust-identity-provider adds the stored data and these rules, with their tests. Until then, no group is trusted and full sync is off, so each protected group refuses the add.
- Suspension, mass-removal alerts, and identifying-attribute changes, which ship in their own changes
- Other-admin notice and event delivery, which ship with events

Depends on:

- guide-implies-protected-groups-refuse
- fresh-authentication-window-0-turns
- check-reach-when-grant-membership

## Moved to other changes

Version 11 of this change had tasks that need parts that are not on main. Each one moved, with its text, to the change that owns its precondition:

- Task 1.3 (route tests of the sign-in configuration routes, with the audit entry, the WARN alert and a 500 on an audit failure): main already gates these routes with `server:manage-sign-in` and the fresh step (`internal/api/server/providers.go`, `checkTokenFreshness`), and writes an audit entry. The SCIM token part moved to the change scim (task 1.5). For the WARN alert and the 500 on an audit failure of a change to a sign-in provider, a claim mapping or an account matching rule, no change owns the work. It is an open question in RFC 21 ("Open questions").
- Task 1.4 (a race test of a concurrent group close): moved to the change let-group-trust-identity-provider (task 1.2). No function on main closes a group: `ClosedToIdentityProvider` is a stored field.
- Task 1.5 (an atomic SCIM PATCH and a status for each Bulk operation): moved to the change scim (task 1.6). No SCIM adapter is on main.
- Task 2.2 (the audit entry and the WARN alert, and the 168-hour token expiry check with a stored alert record): the SCIM token part moved to the change scim (task 2.4). The alert on a change of the sign-in settings is the open question in RFC 21.
- Task 2.4 (new actions in the sensitive action list): dropped. The list on main is derived from the action families (`pkg/access/access.go`, `SensitiveActions`), so a new action of those families is in the list with no other change.
- Task 3.1 (round-trip budgets): narrowed to the sign-in flows that the read of the closed switch can change.
- Task 4.1 (the docs page and its e2e docs test): narrowed to the sentence of the protected-groups guide. The SCIM refusal goes on the SCIM docs page of the change scim.
- Task 4.2 (the full e2e of a refused SCIM add and a refused claim): the SCIM part moved to the change scim (task 4.1). No e2e step of the narrowed change fits: the e2e suite has no identity provider that sends group claims.
- The requirements "SCIM error", "Atomic SCIM patch" and "Bulk status per operation", and the requirements of `specs/idp-config-alerts` for a SCIM token, moved to the change scim. The other requirements of `specs/idp-config-alerts` are the open question in RFC 21.

## Usability

Where the path still costs the person time or surprises them:

- The audit entry of a refused add names the group and the rule, so the administrator fixes the mapping or the group.
- A skipped claim at sign-in still signs the person in, so one bad mapping does not lock the person out.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Main defines the sign-in failure error code used by sign-in refusals. (`internal/errcode/catalog_signin.go:8`)
- Main has a grant race test that covers membership removal races. (`pkg/access/race_test.go:169`)
- Main has a blocklist input-length test for sign-in names. (`pkg/localuser/blocklist/blocklist_test.go:115`)
- Main has a check make target that gates this change. (`Makefile:14 (make target check)`)
- Main has the one function that applies the group values of claims and SCIM. (`pkg/principal/groupclaims.go:112`, `GroupClaimApplier.ApplyGroupClaims`)
- Main keeps its rules once, for both dialects, and refuses only a group that is not local. (`internal/store/groupclaims/groupclaims.go:192` `ApplyGroupClaims`, `:320` `run.add`)
- Main stores the closed switch of a group. (`pkg/principal/principal.go:236`, `Group.ClosedToIdentityProvider`)
- Main derives a protected group from its reach and fails closed. (`pkg/access/reach.go:526` `Protected`, `pkg/access/protected_batch.go:25` `ProtectedGroups`)
- Main gates each sign-in provider route with `server:manage-sign-in` and the fresh step, and writes an audit entry for each change. (`internal/api/server/providers.go:159`, `:278`, `:346`, `:403`, `checkTokenFreshness`)
- Main derives the sensitive action list from the action families. (`pkg/access/access.go:302`, `SensitiveActions`)
- Main signs a person in when the one function refuses an add of a group claim. (`internal/signinsvc/service.go:615`, `applyGroups`)
- Main skips the conformance cases of the protected and the closed rule. (`pkg/principal/principaltest/groupclaims.go:459` and `:461`, `RunGroupClaims`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 70: Act-as reach, identity provider groups and break-glass accounts** (not owner-tagged).

- Decisions that apply: 11 (changed), 12 (extended), 14 (extended), 15 (current), 16 (extended), 17 (extended), 18 (current), 22 (extended).
- Changed by: ADR 142 changes decision 26; ADR 142 extends decision 13; ADR 210 changes; ADR 216 changes decisions 11, 23, 24 and 28; ADR 222 extends decisions 16, 17 and 23; ADR 227 extends decisions 16, 17 and 23; ADR 245 changes decisions 26 and 27; ADR 306 changes decisions 24, 25 and 26; ADR 306 extends decision 21; ADR 320 extends decision 12; ADR 321 extends decision 19; ADR 332 extends decisions 12, 14, 16 and 22; ADR 354 changes decision 13; ADR 369 changes decision 9. Chain to the end: ADR 142, ADR 210, ADR 216, ADR 222, ADR 227, ADR 245, ADR 306, ADR 320, ADR 321, ADR 332, ADR 354, ADR 369, ADR 149, ADR 297, ADR 247, ADR 286, ADR 273, ADR 335, ADR 351, ADR 301, ADR 339, ADR 295, ADR 370, ADR 333.
- Current rule: this ADR, with ADR 142, 210, 216, 222, 227, 245, 306, 320, 321, 332, 354, 369.
- Quote: "The identity provider cannot add a member to a protected group."
- Quote: "Each membership records its source."
- Quote: "One rule for SCIM and for sign-in claims."
- Quote: "`server:manage-sign-in` gates the sign-in settings."
- Quote: "A switch closes any group."
- Quote: "A group can trust the identity provider."
- Effect: The one function applies the same refusal rule to every source, and records the source. The gate of the configuration routes is on main. The alert parts moved (see "Moved to other changes").
- Conflict: none.

**ADR 320: One sign-in path for every sign-in method** (owner-tagged: decision 14).

- Decisions that apply: 12 (changed), 13 (current), 14 (current).
- Changed by: ADR 332 changes decision 12. Chain to the end: ADR 332.
- Current rule: this ADR, with ADR 332.
- Quote: "One function applies the group values (PM)."
- Quote: "The rules of ADR 70 apply as they are (owner, ADR 70)."
- Effect: The one function is the single place where the mapping meets the refusal rules for every sign-in method.
- Conflict: none.

**ADR 332: SAML starts at the service provider, and group claims map by rule** (owner-tagged (all decisions)).

- Decisions that apply: 8 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The rules are a sensitive setting (owner, 2026-11-07)."
- Effect: This change does not change the gate of a claim rule. The gate is on main. The alert part is the open question in RFC 21.
- Conflict: none.

**ADR 306: Break-glass: the session limit, the mass-suspension alert and the disable rules** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 6 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "A site admin may disable a break-glass principal (owner, 2026-10-20, accepted as written for now)."
- Quote: "Delete and sweep (owner, 2026-10-20, accepted as written for now)."
- Effect: The sweep rule stays as it is; this change does not alter it.
- Conflict: none.

## Open questions

none

The question of the durable alert channel moved with the alerts (see "Moved to other changes").

Questions considered and answered:

- Where does the refusal logic live? In the existing `ApplyGroupClaims`, the one function of ADR 320 decision 14, with its port in `pkg/principal` and its rules in `internal/store/groupclaims`. A second function would break that decision.
- Which change adds the trust and full-sync data? let-group-trust-identity-provider. This change keeps the closed and the protected rule only.
- What wins when a group is closed and trusted? Closed wins, per ADR 70 decisions 15 to 17 read together.
- Does an identity provider add overwrite a local source? No. The local source stays and one audit entry names both sources.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
