# The calls to the server when the records are full

Issue: #4096.

## Why

A **developer** runs an apply behind the job proxy. A step of the job makes many requests, and the records of the job proxy reach their limit. The job proxy then refuses each new request, also the ones to the OpenDustpan server. So the launcher cannot save the last state, and it cannot report the end of the phase. The infrastructure changed, and the state does not show it. A step can cause this on purpose: it can fill the 256 MiB of the proxy log in a few minutes.

## What Changes

1. When the job proxy cannot keep the records of a request (its buffer of 10,000 records is full or the server refused the records because the 256 MiB log is full), only a tunnel to the exact host and port of the configured OpenDustpan server for the active phase goes on. The job proxy pins the destination that the outbound guard checked, keeps TLS verification end to end and the normal authorization of the server, denies each other target, and stops at the end of the phase. Each other request is refused, as before.
2. Each such tunnel counts as a missing request. So the job shows "Connection records are not complete", with the number.
3. The audit log names the number of the missing requests of the phase, in the entry of the end of the phase or in the entry of the late end mark.
4. The coordinator of the runner writes an error log line with the operation and the number of the missing requests, so that the runner operator gets the alert.
5. ADR 485 records the exception to ADR 330 decision 10 that the project owner accepted on 31 December 2026.

### Not in this change

- A step can open tunnels to the server too, up to the limit of 64. It needs a token to do something there. The server records and checks each call.
- A CONNECT proxy cannot enforce HTTP paths inside TLS. A shared endpoint that can forward arbitrary traffic needs a dedicated destination before this exception is safe.

## Usability

The person sees the saved state and the end of the job. The job says "Connection records are not complete" with the number of the missing records. The runner operator sees the alert in the log of the coordinator. No other step is necessary.

## ADR check

- **ADR 330 decision 10** (owner; changed by ADR 485): "If the job proxy cannot send its records, it refuses new requests when its buffer of 10,000 records is full. No request passes without a record." ADR 485 changes decision 10 in part. The project owner accepted this narrow exception on 31 December 2026: only the exact configured server host and port, destination pinned, TLS verification and normal server authorization preserved, other targets denied, stop at phase end, records marked partial, each omission counted in the phase audit and alerted to the runner operator, and no general unrecorded tunnel.
- **ADR 485** (accepted 2026-12-31; owner): "When the 256 MiB connection record budget is full or records are refused, the job proxy permits only a tunnel to the exact host and port of the OpenDustpan server configured for the active phase." It rejects a general unrecorded tunnel and records that a CONNECT proxy cannot enforce HTTP paths inside TLS; a shared endpoint that can forward arbitrary traffic needs a dedicated destination.
- **ADR 250** (owner), defense in depth: the exception opens no other host. The rules of the job, the outbound guard, the limit of the connections and the authorization of the server still apply.

The "Changed by" chain of ADR 330 ends at ADR 485. The current rule of ADR 330 in `docs/adr/INDEX.md` is ADR 330 with ADR 353, 430 and 485. The "Changed by" chains are in `docs/adr/INDEX.md`.

## Open questions

none

Questions considered:

- Can a step use the exception to send data out with no record? Only to the exact configured host and port of the OpenDustpan server, which the operator controls and which has its own audit log. The job proxy matches the exact host and port, pins the checked address, and preserves TLS verification and the authorization of the server.
- Does the exception hold after the end of the phase? No. No tunnel passes after the end of the phase.
- Can the proxy restrict the HTTP paths inside the tunnel? No. A CONNECT proxy cannot enforce HTTP paths inside TLS. A shared endpoint that can forward arbitrary traffic needs a dedicated destination before this exception is safe.
