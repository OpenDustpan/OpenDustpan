# The calls to the server when the records are full

Issue: #4096.

## Why

A **developer** runs an apply behind the job proxy. A step of the job makes many requests, and the records of the job proxy reach their limit. The job proxy then refuses each new request, also the ones to the OpenDustpan server. So the launcher cannot save the last state, and it cannot report the end of the phase. The infrastructure changed, and the state does not show it. A step can cause this on purpose: it can fill the 256 MiB of the proxy log in a few minutes.

## What Changes

1. When the job proxy cannot keep the records of a request, a tunnel to the OpenDustpan server still goes on. Each other request is refused, as before.
2. Each such tunnel counts as a missing request. So the job shows "Connection records are not complete", with the number.
3. The audit log names the number of the missing requests of the phase, in the entry of the end of the phase or in the entry of the late end mark.
4. A new ADR records the exception to ADR 330 decision 10, after the project owner agreed.

### Not in this change

- A step can open tunnels to the server too, up to the limit of 64. It needs a token to do something there. The server records and checks each call.

## Usability

The person sees the saved state and the end of the job. The job says "Connection records are not complete" with the number of the missing records. No other step is necessary.

## ADR check

- **ADR 330 decision 10** (owner): "If the job proxy cannot send its records, it refuses new requests when its buffer of 10,000 records is full. No request passes without a record." **This change makes an exception to it, for the server only. It must not merge before the project owner agrees.**
- **ADR 250** (owner), defense in depth: the exception opens no other host. The rules of the job, the outbound guard, the limit of the connections and the authorization of the server still apply.

The "Changed by" chains are in `docs/adr/INDEX.md`.

## Open questions

none

Questions considered:

- Can a step use the exception to send data out with no record? Only to the OpenDustpan server, which the operator controls and which has its own audit log. The job proxy matches the exact host and port of the server.
- Does the exception hold after the end of the phase? No. The phase takes no more calls then.
