# 426. Registry file URLs use a purpose key of the session key ring

Status: accepted · 2026-12-18. Records the decision of the project owner. Signed URLs use the session key ring, with a purpose key for each use. ADR 217 and ADR 297 apply as ADR 420 changes them.

Changes:

- Extends ADR 420 decision 4: the catalog of purpose keys gets the row `opendustpan registry-file-url v1`.

## Context

The provider registry protocol and the module registry protocol of OpenTofu
give out signed file URLs. OpenTofu downloads the files with no credential.
Each server process made a random key at start, so a URL that one process
signed failed on another process of the same installation. Milestone 7 (ADR
280) runs two or more processes behind one load balancer, so `tofu init`
failed when the file request reached another process.

ADR 420 allows a purpose key from a session key version. Each process reads
the same session key ring from the database, so each process can verify a
URL that another process signed.

## Decision

1. **The key (owner).** A signed file URL of the registry protocols (a
   provider file, a mirror file and a module archive) has the MAC
   HMAC-SHA-256 under the purpose key `opendustpan registry-file-url v1` of
   the session key version that seals now. The verify accepts each version
   that is not retired. The server makes no other key for these URLs.
2. **The catalog row.**

   | Purpose label | Parent | Salt | Use |
   | --- | --- | --- | --- |
   | `opendustpan registry-file-url v1` | the session key version that seals now (verify: any version that is not retired) | none | HMAC-SHA-256 of a signed file URL of the OpenTofu registry protocols |

3. **The URL.** The query holds `v=1`, `kid` (the ID of the session key
   version), `expires` (Unix seconds) and `sig` (the prefix `rf1.` and the
   base64url MAC). The MAC input holds the format, the kind of file, the
   expiry and the address of the file, each one with its length. A URL is
   valid for 300 seconds. A verify accepts 60 seconds of skew between the
   clocks of two processes, so a URL works for at most 360 seconds. This is
   shorter than the time from the last seal of a version to its retirement
   (ADR 420 decision 5).
4. **The refusals.** A changed, expired or foreign URL, an unknown format,
   or a retired or unknown version gets 403 with the code
   `registry.signature-invalid` and a denied audit entry through the shared
   denial limiter. A ring that cannot give a key gets 503 with
   `Retry-After`.

## Consequences

- A URL that one process signs works on each process of the installation.
- A rotation that retires every session key version, and a restore, end
  each signed file URL within one reload interval (1 minute).
- The server drops the library option that set a fixed URL key. No tag
  shipped it (ADR 322).
