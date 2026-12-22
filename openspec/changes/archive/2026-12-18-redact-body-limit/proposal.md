---
version: 1
---

Issue: #3256.

## Why

**Persona: namespace administrator.** A job log holds a secret that a tool printed. The administrator posts `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions` with up to 100 substitutions of up to 4096 bytes each. A match of control bytes is sent as `\u00XX` escapes, 6 bytes of JSON for each byte. 100 such matches need about 2.4 MB of JSON. The body limit of the route was 1 MiB, so the server answered 413 `request.body-too-large` for a request that the limits of the fields allow. The administrator had no way to send it in one request.

Evidence: `internal/api/jobs/redact.go` set `maxRedactBody = 1 << 20`. `job.MaxSubstitutions` is 100 and `job.MaxSubstitutionBytes` is 4096. 100 × 4096 × 6 = 2,457,600 bytes.

A match also cannot hold a byte that is not valid UTF-8. The API description did not say so.

## What Changes

- The body limit of the redaction route is derived from the limits of the fields: `job.MaxSubstitutions` matches of `job.MaxSubstitutionBytes` bytes, each byte in its longest JSON form (6 bytes), a version of 64 bytes in its longest form, a reason of `history.MaxReasonLength` runes in their longest form (12 bytes, a surrogate pair), and 4 KiB for the field names and white space. Today that is 2,475,380 bytes.
- The API description states the rule for a match: UTF-8 text only. A body with a byte that is not valid UTF-8, or with a lone surrogate escape, gets 400 `request.body-invalid`.

Fix boundary: the handler of the redaction route and its entry in the API description. The limits of the fields do not change.

Upgrade path: none. The limit only grows.

## ADR check

No ADR sets the body limit of this route. The API stays a tool-neutral API, which can change before 1.0 (ADR 73, "Until 1.0, everything else can break").

## Check

- A test sends the largest valid request, each match 4096 `\u0001` escapes and a reason of 1000 surrogate pairs. The handler accepts it.
- A test sends a body one byte over the limit. The handler answers 413 with the limit and writes a denial entry.
- A test sends a match with a byte that is not UTF-8 and one with a lone surrogate escape. The handler answers 400.

## Open questions

none

- Could a client send more white space than 4 KiB? Yes. The limit covers each value at its longest form and a fixed room for the frame. A client that adds more white space than that gets 413, as for any route. This is the same rule as the other routes.
- Must a match carry a byte that is not UTF-8? No. The request is JSON, and a JSON string holds only Unicode text. The description now says so.
