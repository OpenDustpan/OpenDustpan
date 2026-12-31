## 1. Decisions

- [ ] 1.1 Get the answers of the owner to both open questions of `proposal.md`.

## 2. Build

- [ ] 2.1 SECURITY. Derive the address set from the stored plan and store the scope. Check: a claim whose set differs from the plan, a custom step and an unreadable plan give the whole unit. A later state lock widens the scope in the same transaction. A later claim cannot narrow it.
- [ ] 2.2 SECURITY. Let a disjoint claim pass and refuse an overlap. Check: the HTTP 409 error names the ended claim, the address and the release command, and a plain state lock is refused.
- [ ] 2.3 SECURITY. Let the refresh job pass and end the hold. Check: a drift check, a job of another operation that names itself a refresh, a refresh with a custom step, a refresh from a person's machine and a refresh that began before the hold opened do not.
- [ ] 2.4 SECURITY. Check `unit:manage` for the release of this scope. Check: a denied audit entry without it.
- [ ] 2.5 Remove the interim rule from `docs/guides/runners.md`. Check: an e2e step runs two applies that share no address, and one of them is killed.
