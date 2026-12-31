---
version: 7
---

Roadmap: `docs/roadmap.md:141` (Sign-in methods).

## Why

The sign-in matrix runs the six methods against the real server binary on
SQLite and PostgreSQL. The binary refuses the loopback fixture of the trusted
header on the key URL, and the production key URL client has no allowed-range
setting. The matrix therefore skips the trusted-header case in binary mode.

## What Changes

- Add the setting `--header-allowed-ranges` (`DUSTPAN_HEADER_ALLOWED_RANGES`,
  `header.allowedRanges`) for the key URL of a trusted header. The default
  allows public addresses only. A range opens private-network addresses only
  and never loopback, link-local, cloud metadata, unspecified or multicast
  addresses. The ranges apply to the trusted-header key URL only, never to a
  CAS server URL, and the CAS ranges never apply to a key URL.
- The answer of a header provider shows the effective ranges in
  `header.allowedRanges`.
- The e2e matrix passes the one-address range of the private test key server,
  so the trusted-header method runs against the real binary on both stores.

Out of scope:

- Loopback access for a key URL. No test seam reaches the server binary.

## ADR check

**ADR 321: LDAP, SAML, CAS, OAuth 2.0 groups and trusted-header sign-in**
(not owner-tagged).

- Decisions that apply: 1 (current), 35 (current), 36 (changed by ADR 397).
- Changed by: ADR 332 changes decisions 19, 30, 33 and 38; ADR 332 extends
  decisions 13, 14, 15 and 22; ADR 397 changes decisions 29 and 36; ADR 397
  extends decision 7. Chain to the end: ADR 332, ADR 397.
- Current rule: this ADR, with ADR 332 and ADR 397.
- Quote: "The key URL of the `jwt` mode of the trusted header." (decision 1,
  the URLs that the egress rules cover).
- Effect: The key URL keeps the egress rules. A range opens only
  private-network addresses, with the same parse and denied addresses as the
  other allowed-range settings.
- Conflict: none.

**ADR 250: Defense in depth for security code** (not owner-tagged).

- Decisions that apply: 1 to 8 (current).
- Changed by: ADR 382 extends decision 3; ADR 396 extends decision 5.
- Current rule: this ADR, with ADR 382 and ADR 396.
- Effect: The flag parser, `NewServer` and the request dial guard each refuse a
  wide or unsafe range; the provider create and the key read each check the
  URL and the address. Each layer has a test that fails when the layer is
  removed.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Can an operator open the loopback address for a key URL? No.
  `egress.ParseAllowedRanges` and `neverOpened` refuse loopback and every range
  that starts in a denied address.
- Does a CAS range open a key URL? No. The two settings have separate egress
  rules, and a test keeps them separate.
- Does the setting change the default? No. An empty list allows public
  addresses only.
