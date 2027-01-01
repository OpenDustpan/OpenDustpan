# Design

## Layers against a replay

1. The proof window: each instance refuses a proof more than 60 seconds from its
   own clock. This layer helps only when the instance has another clock than the
   database.
2. The nonce: the primary key of `runner_nonces` lets one use of a nonce in.
3. The expiry on the clock of the database: a proof whose nonce the store may
   have deleted is refused.

## The order in the transaction

1. Insert the nonce. No row means a replay. An insert that meets an uncommitted
   delete of the same nonce waits for it.
2. Read the clock of the database. PostgreSQL returns `clock_timestamp()` from
   the insert, so the number of round trips stays the same.
3. Refuse the proof if its expiry passed. The transaction rolls back.
4. Delete the nonces whose expiry passed at the same time.
5. Ask the rate limit of a poll. A refusal rolls back.

A delete at time T1 removes only nonces with an expiry before T1. An insert that
does not see the nonce runs after that delete, and reads T2, which is not before
T1. So step 3 refuses it. This needs a database clock that does not go back.

A read of the clock before the insert is wrong: the insert can wait for the
delete, and the time is then too early. A test on PostgreSQL holds the delete
open to prove this.

## The interface

`UseNonce` and `UseNonceIf` take no time of the caller, so no caller can bring the
clock of an instance back into the decision.

`IssueHandoffToken` takes the fence of the namespace and a function that returns the
entries of a replacement, as `Join` does. The store calls the function only when
there was an earlier token, and appends the entries in the transaction of the
replacement. A failed append gives an error and changes nothing.
