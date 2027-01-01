# 467. The credential kind `server` names the work that the server starts by itself

Status: accepted · 2026-12-22. Decided by the lead, delegated by the project owner on 2026-12-22

Changes:

- Changes ADR 223 decision 4: the credential kind also takes `server`.
- Changes ADR 226 decision 4: `principal.credential` also takes `server`.
- Extends ADR 370 decision 2: a housekeeping principal acts with the credential kind `server`.

## Context

The gates and the access limits know four credential kinds: `session`,
`access-token`, `job-token` and `trust-token` (ADR 223 decision 4, ADR 226
decision 4). That list is an owner decision of 2026-10-18.

The server also starts work by itself. No client asks for it, so it has no
credential of these four kinds:

- An automatic start of a job runs as the run-as service principal of its
  trigger. The gates refused such a principal, because they had no name for its
  credential.
- A housekeeping principal (ADR 370) had no credential kind. The access limits
  read it as an access token. So a limit such as "no service deletes a token"
  also stopped the token sweep, and its author could not know that.

The project owner delegated the decision on the kind `server` to the lead on
22 December 2026. The rest of ADR 223 decision 4 does not change.

## Decision

Decided by the lead, delegated by the project owner on 2026-12-22. These are not the
words of the owner. The delegation covers only the new kind.

1. **A new kind.** `server` is the credential kind of work that the server
   starts by itself. Access limits, gates and approval rules can name it as
   `context.principal.credential == "server"`. No client can present it: no
   authenticator gives it. A principal with this credential that is not a
   service is refused.
2. **An old limit does not stop the housekeeping.** An access limit holds for a
   housekeeping principal only when its text holds the value `"server"`. The
   save refuses a limit that names a housekeeping principal by its ID and not
   the value `"server"`, because such a limit would never hold. A stored limit
   that the engine cannot read or refuses holds for the housekeeping, so the call
   fails closed. This is a code rule, and the page of the code rules lists it.
3. **An automatic start meets every gate.** The server checks the start of a plan
   or an apply as the service principal that it runs as, with the kind `server`.
   Each limit and each gate holds for it, also one that does not name `server`.
   A gate that needs an approval holds the job until the requirement is met.
   The start itself never counts as an approval.
4. **A refusal is visible.** A refused automatic start writes an audit entry with
   the outcome `denied`. The entry names the rule and the event that started the
   work. A refused housekeeping call has a decision record and a `denied` entry.

## Consequences

- An installation limit for machines does not stop the housekeeping. A team that
  wants to stop one task revokes its grant (ADR 370), or names `server` in the
  limit.
- A stored limit that names a housekeeping principal by its ID and not
  `"server"` stops holding for that principal. No release had such a limit.
- The value counts in each place of a condition, also in a comparison with
  another fact, for example a collection with the name `server`. So a limit
  can hold for the housekeeping by accident. A pattern such as `like "serv*"` or
  `like "server"` is not the value, so a limit with only a pattern does not hold.
- A limit can name the value and still match no call of the server, for example
  with `!=`. The save does not find this.
- A limit with `context.principal.credential != "server"` holds for each caller
  except the server.
- A limit that names `server` and no principal can stop each housekeeping task.
  The author named the server, so this is no surprise.
- The pull request that adds the caller of the automatic start builds decisions 3
  and 4 for the start. Until then, no automatic start reaches the gates.
