# 485. The calls to the server when the records are full

Status: accepted · 2026-12-31. Decided by the project owner on 31 December 2026.

Changes:

- Changes ADR 330 decision 10: only the configured OpenDustpan server host and port can go on when records are full or refused.

## Context

A step can fill the 256 MiB connection record budget of the job proxy in a few
minutes. The job proxy then refuses each new request, also the calls of the
launcher to the OpenDustpan server. Then the launcher cannot save the last state
or report the end of the phase. The infrastructure changed, and the state does
not show it.

## Decision

The project owner accepted this narrow exception to ADR 330 decision 10 on
31 December 2026.

1. **Only the server destination, only at the limits (owner, 2026-12-31).** When
   the 256 MiB connection record budget is full or records are refused, the job
   proxy permits only a tunnel to the exact host and port of the OpenDustpan
   server configured for the active phase. It denies each other target,
   including the same host on another port. Each other request is refused, as
   before.
2. **Pin the destination (owner, 2026-12-31).** The job proxy resolves the
   configured server host, checks each address with the outbound guard, and
   connects only to the address that it checked. The destination cannot change
   between the check and the connection.
3. **Preserve TLS verification and normal server authorization (owner,
   2026-12-31).** The exception opens a tunnel only. TLS stays end to end with
   the verification of the server certificate, without an end by the job proxy.
   The routes, credentials, grants, audit log and state lock of the server do
   not change. A job or a step still needs its own valid credential for each
   call.
4. **Stop at the end of the phase (owner, 2026-12-31).** After the phase ends,
   no tunnel passes, also not one to the server. The end of the phase and the
   close of the proxy stop the exception.
5. **Mark the records partial and count each omission (owner, 2026-12-31).**
   Each tunnel that goes on with no record counts as a missing request. The job
   shows that its connection records are not complete, with the number. The
   end mark reports the number. The audit entry of the end of the phase has the
   `missing` change with the number.
6. **Alert the runner operator (owner, 2026-12-31).** When a job proxy closes
   with one or more missing records, the coordinator of the runner writes an
   error log line with the operation and the number. The runner operator reads
   this line.
7. **No general unrecorded tunnel (owner, 2026-12-31).** The exception is only
   for the server destination. A CONNECT proxy cannot enforce HTTP paths inside
   TLS. A shared endpoint that can forward arbitrary traffic needs a dedicated
   destination before this exception is safe.

## Consequences

- The exception changes ADR 330 decision 10 only for the exact configured server
  host and port and only for a full or refused record budget. A request to any
  other target still gets no connection with no record.
- A step can use the same tunnel to the server while the records are full. It
  gets no more than its credential and the authorization of the server allow.
  The server records each call in its audit log. The proxy record of such a call
  is absent, and the job shows its records as not complete.
- The server endpoint must be a dedicated destination. Do not use a shared
  endpoint that can forward arbitrary traffic for this exception.
