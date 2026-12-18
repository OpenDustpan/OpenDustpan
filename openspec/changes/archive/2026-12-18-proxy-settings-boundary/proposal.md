---
version: 1
---

Issue: #3764.

## Why

**Persona: namespace administrator.** An administrator saves the proxy settings of a runner pool. The save must refuse input that it would change or that is not a valid host, and each refusal must leave a record.

Three faults on main:

1. The JSON decoder replaces each invalid UTF-8 byte in the upstream credential with U+FFFD. The server saves the changed value with 200. The UTF-8 check of the service cannot see it.
2. An `upstreamProxy` with a host of 10 kB that is not a DNS name saves with 200. Only the 16 KiB body limit applies.
3. A save that a check refuses writes no audit entry.

## What Changes

- The handler refuses a body with a byte that is not valid UTF-8, or a lone surrogate escape, with 400, before the decode. It does not change the input.
- The upstream host must be an IP address or a DNS name in the letters-digits-hyphens form: labels of 1 to 63 characters, at most 253 characters, one trailing dot allowed. The whole URL has at most 2048 bytes. The field error does not repeat the value.
- A refused save writes one denied audit entry. It names the field from a fixed list and holds no value. The handler writes it for refusals of the content type, the size, the `If-Match` header and the body. The service writes it for refusals of the settings and the credential.

Upgrade path: none. The save only becomes stricter, and no tag shipped a stored value that the new checks refuse by design of this change.

## ADR check

**ADR 250 (security code):** check at the boundary with an allowlist, limit the effect, fail closed, and write each denial to the audit log. Effect: this change applies each step. Conflict: none.

## Open questions

none
