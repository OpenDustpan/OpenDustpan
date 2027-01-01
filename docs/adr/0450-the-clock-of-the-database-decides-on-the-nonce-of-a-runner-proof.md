# 450. The clock of the database decides on the nonce of a runner proof

Status: accepted · 2026-12-22. Decisions of the lead, marked "(lead)". No text of the project owner on these points is on record. The owner approved every decision of ADR 131, and this ADR keeps the values of its decision 13.

Changes:

- Extends ADR 131 decision 13: the clock of the database decides when a nonce ends, and the server refuses a proof after that time. No value of the decision changes.
- Changes ADR 133 decision 5: the clocks of the instances have no bound for the protection against a replay.
- Extends ADR 133 decision 9: a handoff token that replaces an earlier one writes an audit entry.

The lead decided this on 2026-12-22, and the owner can change it.

## Context

Four paths of the runner protocol are not safe to repeat: the rotation, the
poll, the handoff and the session exchange. The server keeps the nonce of each
proof on these paths, and refuses the same nonce again.

ADR 133 decision 5 let each instance delete expired nonces on its own clock. It
set a bound for that: the clocks of two instances differ by at most 60 seconds.
Nothing measured the bound. An instance whose clock was 61 seconds ahead deleted
a nonce that another instance still needed. The other instance then accepted the
same proof a second time. An instance that was behind had the same effect.

A replay of a handoff request gives an attacker who can read the answer a new
handoff token. The new token makes the earlier one void (ADR 133 decision 9).
No audit entry told the operator that this happened.

## Decision

1. **One clock (lead).** The store reads the clock of the database one time in the
   transaction that keeps the nonce. It reads the clock after the insert of the
   nonce. No caller passes a time to `runner.SessionStore.UseNonce`.
2. **A proof after its nonce expiry is refused (lead).** The nonce expiry stays 2
   minutes after the time of the proof (`runner.NonceExpiry`). When it passed on
   the clock of the database, the store refuses the proof with
   `runner.ErrProofStale` and keeps no nonce. The answer is 401 `bad-proof`.
3. **The delete uses the same time (lead).** The store then deletes the nonces
   whose expiry passed at the time of decision 1. If a nonce is gone, a later use
   reads a later time, so decision 2 refuses its proof.
4. **The proof window stays (lead).** Each instance still refuses a proof more than
   60 seconds from its own clock. This is a separate check. It adds protection only
   when the instance has another clock than the database. With SQLite, or with
   PostgreSQL on the same host, one clock drives both checks.
5. **A refused nonce writes a denied entry (lead).** A replay or a stale proof of a
   verified runner writes the action `runner.request.refused` with the reason
   `nonce-replay` or `proof-stale`. A session exchange writes
   `runner.session.refused`, as before, and has the new reason `proof-stale`. The
   limit of repeated entries counts each reason on its own, so a stale proof hides
   no replay.
6. **A replaced handoff token writes an entry (lead).** The entry
   `handoff-replaced` names the runner, the operation, the kind of the session,
   and the state and the expiry of the earlier token. The state is `good`,
   `expired` or `used`. The entry never holds a token or its hash. The store
   writes the entry in the transaction of the replacement. When the entry cannot
   be written, nothing changes and the earlier token stays.
7. **A claim has a limit of handoff requests (lead).** Each instance accepts 2
   requests in one second for one claim and one kind of session. It refuses the
   next one with 429 `rate-limited` before it writes a token or an entry, and
   writes a denied entry `runner.handoff.refused`. So the limit bounds the entries
   of decision 6, and no replacement is without its entry.

## What stays of ADR 131 decision 13

This ADR makes decision 13 stricter and keeps its values: the four paths, the
proof window of 60 seconds, the 60 seconds of `runner.MaxClockSkew`, the 2
minutes of `runner.NonceTTL`, and the answer `bad-proof`. Only the clock that ends
a nonce is new, with the refusal of a proof after that time.

## What the check adds for an honest runner

The proof window already refuses a runner whose clock is more than 60 seconds
from the clock of the instance. The new check compares the time of the proof
with the clock of the database.

- An instance and a runner that agree with the database see no change.
- An instance that is ahead of the database sees no change. The store keeps its
  nonces longer.
- An instance that is behind can now refuse a proof that it accepted before.
  This needs a runner that is behind too: the time of the proof must be more
  than 2 minutes behind the database. So an instance needs to be more than 1
  minute behind (`runner.MaxClockSkew`). The error text tells the operator to
  synchronize the clocks of the server instances.

The refusal is a failure that the operator can see. Before, the same setup
accepted a replay with no sign.

## Not chosen

- **A larger bound.** Each bound fails for a larger difference, and the server
  does not measure the difference.
- **A nonce that never expires.** The table grows without a limit.
- **A reason in the answer that names a replaced token.** The server deletes the
  replaced token, so it cannot tell a replaced token from one that it never
  issued. The launcher gets `not-found`, as before. An operator finds the cause
  in the entry `handoff-replaced`.

## Consequences

- The protection against a replay does not depend on the clocks of the instances.
- The rule relies on a database clock that does not go back. If the clock goes
  back after a delete, for example at a failover of the database to a host that
  is behind, a deleted nonce can pass this check. The proof window then limits the
  replay only if the clock of the instance did not go back too. When one clock
  drives the instance and the database, no other check stops the replay.
- A failover to an asynchronous replica can lose a nonce that the database
  committed just before. The same proof then works again until its window ends.
- The protection starts when all instances run the version with this rule. During
  a rolling upgrade, an instance with the earlier version still deletes nonces on
  its own clock.
- The expiry of a handoff token and the proof window stay on the clock of the
  instance.
- A handoff request now takes the lock of the namespace row, as the other changes
  of a runner do, and the store refuses a request with a stale fence.
