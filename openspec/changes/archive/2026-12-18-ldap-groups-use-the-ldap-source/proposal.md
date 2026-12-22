---
version: 1
---

Issue: #2951.

## Why

**Persona: site administrator.** ADR 321 decision 6 says that the groups of an LDAP sign-in go through `principal.ApplyGroupClaims` with the source `ldap`. Main applies them, with the protected-group rules, the closed-group rule, an audit entry for each change and the removal count. But `applyGroups` in `internal/signinsvc/service.go` gives every provider the source `claim`, so an LDAP membership cannot be told from a membership of an OIDC or SAML provider, and a mapping of the source `claim` applies to an LDAP sign-in.

What main already does (checked on the current main):

- `pkg/dustpan/area_signin.go` gives the sign-in service the group claim applier of the store, with the protected-group check and the cover check.
- `e2e/ldap_group_claims_test.go` signs in through an LDAP provider, adds an open group and refuses a closed and a protected group with an audit entry.
- `applyGroups` records the removals with the kind `identity-provider` and the provider ID.

## What Changes

- `applyGroups` takes the membership source from the method kind of the provider: `ldap` for an LDAP directory, `claim` for the other methods that send group values. A kind with no source changes no membership and fails the sign-in with `ErrNoMembershipSource`.
- The e2e group mappings of the LDAP provider use the source `ldap`.
- The removal count keeps the kind `identity-provider` with the provider ID. The removal log knows two kinds, `identity-provider` and `scim-token`, and an LDAP directory is an identity provider. The spec delta of `manage-ldap-sign-in-providers` said "source kind ldap"; this change brings it in line with the stored kinds.
- The LDAP sign-in guide states the source of a membership and of a mapping.
- The requirement "Groups are read and not applied" of `openspec/specs/ldap-sign-in/spec.md` is older than main, which applies the groups. It now says that the groups are applied with the source `ldap`.

Upgrade path: none. No tag shipped LDAP group claims.

## ADR check

- ADR 321 decision 6: the source `ldap`. This change makes the code follow it.
- ADR 70 decisions 14 and 21, ADR 306: the protected-group rules and the removal alert do not change.

## Open questions

none
