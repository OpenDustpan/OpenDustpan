# 399. TLS 1.3 by default, with explicit exceptions to TLS 1.2

Status: accepted · 2026-12-05. Records the decision of the project owner on RFC 138, of 4 and 5 December 2026, as the lead relayed

Changed by:

- ADR 400 extends decision 1: a connection to the PostgreSQL store needs verified TLS by default, not only TLS 1.3 when it uses TLS.

Changes:

- Changes ADR 27 decision 1: the default minimum version is TLS 1.3. Only an explicit exception allows TLS 1.2.

## Context

[RFC 138](../rfc/0138-post-quantum-readiness.md) asks what OpenDustpan says, shows and changes against a future quantum computer. The main risk today is "harvest now, decrypt later". A hybrid key exchange stops it. Go offers the hybrid groups by default, but only in TLS 1.3.

Today each `tls.Config` in the repository sets `MinVersion: tls.VersionTLS12`. ADR 27 decision 1 says: "The minimum version is TLS 1.2." ADR 27 is not owner-tagged. The owner delegated it and "can supersede it with a new ADR" (ADR 27, Context).

The project owner chose the options of RFC 138 on 4 December 2026. The RFC merged with the owner's review on 5 December 2026. The lead relayed the decision on option F on 5 December 2026: "TLS 1.3 only by default. Configuration allows downgrades down to a very granular level: all connections to TLS 1.2, or only selected outgoing connections, for example to one LDAP server. The documentation covers this in full."

## Decision

### TLS versions

1. **TLS 1.3 only, by default (owner, 2026-12-05).** Each TLS connection that OpenDustpan code accepts or opens uses TLS 1.3 only. Only an exception of decision 2 allows TLS 1.2. This rule covers the built-in listener and each outgoing connection. Examples are the egress HTTP client, LDAP, syslog, the database, the blob store, the launcher, the job proxy and the `opendustpan` CLI.
2. **Two forms of exception (owner, 2026-12-05).** An operator allows TLS 1.2 only through one of these:
   - all connections of a process.
   - one outgoing destination, for example one LDAP server.

   There is no other form. There is no exception for one listener.
3. **The key of a destination exception is an exact `host:port`.** The host is a lowercase DNS name or an IP literal. The start refuses a wildcard or a CIDR range. The proxy rules use the same form (ADR 330 decision 4). The egress allowlist is a separate list (ADR 129 decision 25). A destination needs a match in both lists to use TLS 1.2.
4. **TLS 1.2 is the floor.** No setting allows TLS 1.0 or TLS 1.1.
5. **No silent fallback.** The server never retries a handshake with TLS 1.2 by itself. A handshake that fails on the version gives an error. The error names the destination or the listener. It also names the one setting that allows TLS 1.2 for it.

### Settings

6. **The server has two static settings.** They are:
   - `--allow-tls12` (`DUSTPAN_ALLOW_TLS12`, file key `tls.allowTLS12`): a boolean for all connections of the server.
   - `--tls12-destinations` (`DUSTPAN_TLS12_DESTINATIONS`, file key `tls.tls12Destinations`): a list of `host:port` keys for outgoing connections.

   They come from a flag, a variable or the file only. The database layer does not hold them. A holder of the manage-settings action thus cannot lower the TLS version through the API. A change takes effect at the next start. A reload of the file writes the audit entry and the log lines of ADR 63. The settings resource shows the effective values.
7. **Each other binary reads its own configuration.** The launcher (`dustpan-launcher`) has the same two flags. They apply to its connection to the server and to the connections of its job proxy. The `opendustpan` CLI has `--allow-tls12` (`DUSTPAN_ALLOW_TLS12`) for its connection to the server. No binary reads the TLS policy of another binary.
8. **The start refuses a key that is not valid.** The error names the setting and the rule, never a value of another setting.

### Documentation

9. **The documentation covers each exception in full (owner, 2026-12-05).** A reference page lists each setting, its default and the connections it covers. Two guides follow: "Allow TLS 1.2 for all connections" and "Allow TLS 1.2 for one directory server". Each guide states the risk.

### The other options of RFC 138

10. **The owner chose the order of the other options (owner, 2026-12-04).** It is as the RFC recommends:
    - Option A now. It gives the reference page of the cryptography. It shows the group of each TLS connection in a log field, a counter and an API field.
    - C4 now. It is a test that fixes the behavior of the OpenPGP verifier for a post-quantum key.
    - B1 after F. It is a setting, off by default, that requires the hybrid groups on the built-in listener. B2 is not now.
    - E1 and E2 as follow-ups, each with its cost (option E of RFC 138).
    - C1 goes into the signing ADR of ADR 283 decision 4. C2 waits behind ADR 204. C3 goes into question 7 of RFC 71.
11. **B1 and a TLS 1.2 exception cannot both hold on the listener.** The hybrid groups are TLS 1.3 only. The start refuses `--allow-tls12` together with the B1 setting. The error names both settings.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- NIST SP 800-52 Rev. 2 asks for TLS 1.2 as the minimum and for TLS 1.3 support. It allows no TLS 1.0 or TLS 1.1 for government servers. Decisions 1 and 4 keep inside it.
- HashiCorp Vault sets the TLS minimum of a listener in its configuration file (`tls_min_version`), not through its API. Decision 6 does the same.
- The GitLab Linux package sets `nginx['ssl_protocols']` in its configuration file. Decision 6 does the same.

## Consequences

- One policy type holds the rules of decisions 1 to 5. Its constructor checks them. Each `tls.Config` gets its minimum version from it.
- The questions 1 to 4 of RFC 138 stay open for the changes of A, B1, C1 and E1.
- The OpenSpec changes `tls-version-policy-*` build decisions 1 to 9.
