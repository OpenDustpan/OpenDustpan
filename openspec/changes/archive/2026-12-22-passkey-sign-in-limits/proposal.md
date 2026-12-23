# Bad requests cannot stop a passkey sign-in

## Why

**Persona: site administrator.** The identity provider is down, and the administrator signs in with the passkey of a break-glass account. Another caller of the same source address sent 20 bad requests before. On main, the server then answers 429 to each passkey sign-in of that address for 15 minutes, the break-glass sign-in included. The other caller needs no account and can renew the lock without end. If the operator did not name the reverse proxy as a trusted proxy, all callers have one address, and one caller stops the installation (issue #5965).

The user path after this change:

1. **Start.** The person starts the sign-in. After many starts of the address, the answer comes 1 second later.
2. **Finish.** The browser sends the response. The server checks it, whatever other callers of the address sent.
3. **Settings API.** The operator reads `GET /api/dustpan/v1/settings` and sees the limits and the last peer that may be a reverse proxy with no trust.
4. **Docs page.** `docs/guides/passkeys.md` tells how to read the field and what to do.

Errors that the person may hit, and the one step that helps:

| Error | What the answer says | The step that helps |
| --- | --- | --- |
| No place for the check was free for 5 seconds | 503 `mfa.sign-in-busy` with `Retry-After` | Send the same response again after 1 second |
| Too many finishes wait already | The same 503, at once | Send the same response again after 1 second |
| The challenge is missing, expired or used, and the failure budget is spent | 429 `auth.rate-limited` | Start the sign-in again |
| The proxy is not trusted | A warning in the log, and the peer in the settings API | Add the proxy to `--trusted-proxies` |

## What Changes

- A spent failure budget refuses only a finish with no valid, unused challenge.
- A challenge gives one try for each server process. A response that passed still works once for all processes.
- The checks of the responses have a fixed number of places. Break-glass accounts have a place of their own, and the addresses take turns.
- A break-glass passkey that the process knows has a queue of its own for the lookup.
- The finishes that wait have a limit, and so does the body of a finish.
- The start of a passkey as a second factor has a budget of its own. When the session keys cannot be read, the second factor answers 503.
- An unknown passkey gets a check against a decoy key.
- A start over its budget waits 1 second. The server never refuses it for the budget.
- The settings of the installation show the limits and the last untrusted forwarder. The log has a warning.

Out of scope:

- Settings that change the numbers.
- A limit for a flood of all of the network or all of the CPU time.
- The other kinds of sign-in.

## Usability

Where the path still costs the person time or surprises them:

- During an attack from the same address, the start takes 1 second more and the finish can wait 5 seconds.
- After a wrong passkey, the person starts the sign-in again. The browser does this with no extra step.

## ADR check

- ADR 466 (accepted, "Changed by": none, current rule: this ADR). No decision is owner-tagged. This change implements decisions 1 to 10. Decision 1: "A spent budget never refuses a finish that has a valid, unused challenge."
- ADR 333 (accepted, changed by ADR 466, current rule: this ADR, with ADR 466). Decisions 1 and 2 are owner-tagged: "The server stores no row at the start of the ceremony." and "A start and a failed response write no record." The used challenges are in memory, so both stay true. The last consequence leaves the limits open: "They stay until a later decision changes them."
- ADR 285 decision 15 (PM decision): "A limit by source as well". The budgets for each source stay. Decision 14: "The discoverable passkey sign-in reads no name lock and no factor lock". This change adds no such read.
- ADR 250: each layer stops the attack alone. The design lists the layers.

## Open questions

none

Questions considered and answered:

- Can one caller keep the places full? It can keep the common places busy. The addresses take turns, one address has at most 8 lookups, and a break-glass finish has its own place (ADR 466 decisions 3 and 5).
- Does the warning help an attacker? Each client can send the header, so the text says "may", and no trust follows from it (ADR 466 decision 8).
- Does the settings API show a secret? No. It shows fixed numbers, the trusted proxies and the address of a peer, to a caller with `server:read-settings`.
