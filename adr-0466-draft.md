# 466. A caller who has not signed in cannot spend the passkey sign-in of others

Status: proposed · 2026-12-22

Changes:

- Changes ADR 333, last part of the consequences: this ADR sets the limits on the starts and on the failed finishes of a passkey sign-in.

## Context

A passkey sign-in has a start and a finish. Each source address has two budgets: 30 starts, and 20 failed finishes in 15 minutes. All callers behind one address share them, and a caller needs no account to spend them. A spent budget of failures refuses the start and the finish.

So 20 bad requests from one address shut out each passkey sign-in from that address for 15 minutes, a break-glass sign-in included. The caller can renew this without end. When a reverse proxy is not in the list of trusted proxies, all callers have the address of the proxy. Then one caller shuts out the installation (#5965).

Three facts limit the design:

- The start is usernameless. The server cannot know who starts.
- The start gives a valid sealed challenge to each caller. A valid challenge is no proof of a person.
- A passkey signature cannot be guessed. The budget of failures protects the CPU and the log, not the account.

One signature check is cheap. `openssl speed` on the 4-core build machine gives about 76 µs for ECDSA P-256, 108 µs for Ed25519 and 19 µs for RSA 2048. This is a first indication. The pull request replaces it with a Go benchmark of the check of the server.

## Decision

1. **A spent budget never refuses a finish that has a valid, unused challenge.** The server opens the challenge cookie first. It refuses a finish with no valid challenge without a signature check, and such a finish spends the budget. When the budget is spent, that refusal is 429. A finish with a valid challenge goes on to the signature check, whatever the budget says.
2. **A bad finish uses its challenge up.** The process keeps the ID of the challenge in memory until the challenge expires, at most 5 minutes. It keeps at most 10,000 IDs and then forgets the oldest one. It writes no database row, so bad finishes cannot fill a table. With more than one server process, one challenge gives at most one try for each process. A forgotten ID gives one more try. Both are harmless, because a try costs one signature check and cannot be guessed.
3. **Signature checks run in two lanes.** The server looks up the credential ID before the check.
   - The break-glass lane has one place of its own. Only a finish that names the credential of a break-glass account goes there. A credential ID is random and the server never shows it to a caller who has not signed in, so a stranger cannot enter this lane.
   - The common lane has one place for each two CPU cores, and at least one. An unknown credential ID goes there too.
4. **A full lane makes a finish wait, and the addresses take turns.** A finish waits at most 5 seconds and then gets 503 with `Retry-After`. The wait is outside each database transaction. The server reads the complete body before the wait, with the size limit of today.
5. **An unknown credential ID looks like a wrong signature.** The server checks the signature against a fixed decoy key of the same kind as the most usual passkey (ECDSA P-256). The answer, the audit cause that a caller can see, and the work are the same. The time is about the same, not equal: a key of another kind takes another time.
6. **The start has its own limit and is slowed down, not refused.** Failed finishes never count for it. Over 30 starts, with one more each 2 seconds, each start of the address waits 1 second. The start reads nothing about an account. It writes no database row, and a delayed start writes no audit entry of its own: the limiter writes one entry for each address and minute, with the count of the others.
7. **The server warns about an untrusted proxy.** When a request has a forwarded-for header and its peer is not a trusted proxy, the server may see all callers as one address. It writes a warning to the log, at most one in an hour, with the address of the peer. The settings API shows the time and the peer address of the last such request next to the list of the trusted proxies. The text says "may", because each caller can send this header. The server never shows or logs the value of the header, and it never trusts a peer because of it.

## Rejected options

- **Only a larger budget.** One caller can still spend it.
- **A database row for each bad finish.** It would also hold between processes. But each bad finish then costs a write, which is more than the signature check that it saves, and it needs a cap that a flood can fill.
- **An immediate refusal when the places are full.** The places are then a new limit that callers with no sign-in share.
- **A start that says "break-glass".** Each caller can say it.

## Consequences

- Bad requests from one address no longer shut out a sign-in from the same address. The sign-in can take some seconds more during an attack.
- A person can try a wrong passkey one time for each start. The browser starts again without help from the person.
- A flood that uses all the network or all the CPU still stops the server. That needs a limit in front of the server, and the guide says so.
- The numbers are constants in the code. The settings API shows them. A later decision can make them settings.
- A stolen credential ID of a break-glass account lets a caller fill the break-glass lane. The finish then waits as in the common lane. The ID alone gives no sign-in.

## Tests that prove it

- E2e: 1,000 bad finishes from one address, with and without a valid challenge, and then a break-glass sign-in from the same address passes.
- E2e: 1,000 starts from one address, and then a start and a break-glass sign-in from the same address pass.
- Each place of the common lane is held, and a break-glass finish passes without a wait.
- An unknown credential ID and a wrong signature give the same answer and each run one signature check.
- The second finish with a used challenge runs no signature check.
- A forged forwarded-for header changes neither the address of the budget nor the list of the trusted proxies, and its value is in no log line.
