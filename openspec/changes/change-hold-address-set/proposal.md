# Hold only the address set of a lost apply claim

Issue: #4843. Milestone 8 (concurrent applies on one state) needs this change. The first release does not.

## Why

Dana is a developer. A runner job of another team held only an apply claim, and its runner died. Its change
hold stops the whole workspace. So the apply of Dana waits for a person, although it shares no address with the
lost apply. The owner decided that such an apply goes on.

After this change, the apply of Dana goes on. An apply that shares an address with the lost one gets 409 with
the ended claim, the address and the command of the release.

## What changes

- A change hold gets a scope: the whole unit, or an address set.
- The server derives the set from the stored plan of the job. It never takes the set from the caller.
- The release of a hold on an address set needs `unit:manage`. The end of a refresh job ends it too.

## Depends on

- `change-hold`, which builds the hold on the whole unit.
- `claim-register-uses-closure-check`, which reads the graph of the stored plan.

## ADR check

- **ADR 368** decision 4 (owner): "An apply claim that ends with no final upload keeps its address set held. A
  new apply claim that overlaps the held set fails, and the error names the ended apply claim. The hold stays
  until a person with `unit:manage` clears it with a reason, or a refresh job of the unit ends." This change
  builds it for a runner job.
- **ADR 474** decisions 3 and 4 (lead): the two scopes and the order of the build. It agrees.
- **ADR 439** decision 15 (owner): the alert and the banners. They apply to each scope.

Conflict with an owner-tagged decision: none.

## Open questions

1. **Resources outside the state (the owner).** A refresh reads only the resources that are in the state. It does
   not find a resource that the lost apply made, and it still ends the hold. Does the rule stay?
2. **The local wrapper (the owner).** ADR 368 decision 4 covers its claim too. That claim has no job, so the
   server has no recorded start. What starts its hold?
