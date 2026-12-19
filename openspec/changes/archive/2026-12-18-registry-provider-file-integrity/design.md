# Verify the file selected by a signed provider URL

Keep namespace lookup, release membership and revocation checks ahead of file verification. Use one temporary file per transfer and share the existing plugin spool limit to bound disk use. Hash the bytes while copying, compare the digest and serve the same open file. Check archive length and bound the two metadata files by their publish limits. Release the slot on refusal or close. A full pool returns 503 with a retry delay.

Use the signed file denial limiter with a distinct reason for corruption. A local cache of failed checks would leave other servers listing a damaged version. A persistent flag needs a namespace and release scoped store operation and index filtering on every server.

## ADR check

No ADR is touched. A failed file check does not change the version state. ADR 422 decision 1 says “The server refuses a yank” for OpenTofu versions.
