# 433. The housekeeping namespace roles grow with each housekeeping purpose

Status: accepted · 2026-12-19. Records the guidance of the project owner of 19 December 2026 and how the project manager applied it, as recorded on pull request #5433

Changes:

- Changes ADR 394 decision 1: the list of the five namespace roles is the list of 22 November 2026. Each new housekeeping purpose that acts inside a namespace adds its own namespace role. Each namespace creation writes its grant.

## Context

ADR 370 decision 2 gives each housekeeping purpose its own built-in service principal. ADR 394 decision 2 gives each sweep its own narrow action. ADR 394 decision 1 names five namespace roles. These are the roles of the housekeeping purposes that acted inside a namespace on 22 November 2026. Each namespace creation writes one stored grant for each of them.

The purge of deleted profiles is a new housekeeping purpose. It acts inside each namespace: it purges each deleted profile whose recovery window ended. It runs as the principal `housekeeping:profile-purge`, with the action `profile:purge` and the namespace role `housekeeping-profile-purge`. The text of ADR 394 decision 1 still names five roles.

The owner, as recorded on pull request #5433, 19 December 2026:

```text
"I guess I don't really care in this case. What's more important to me is
that we just audit the reasoning behind it and make sure that everything
still kind of makes sense as it was defined. So whichever is most sensible,
I guess, is the route we should go. Not necessarily trying to follow the
rules too strictly. I guess we should try to be pragmatic, and also I guess
look at which one was authored later and why, like what went into that
decision."
```

The project manager applied this guidance on the same pull request. ADR 394 is later than ADR 370. ADR 394 decision 1 named the five roles that existed then. Its reasoning is one role for each housekeeping purpose, and one stored grant on each namespace that a person can revoke and audit. The new role follows that reasoning, so it stays.

## Decision

1. **The list grows with each purpose (2026-12-19).** Each housekeeping purpose that acts inside a namespace has one namespace role. A new purpose that follows ADR 370 decision 2 and ADR 394 decision 2 adds its own role. ADR 394 decision 1 lists the roles of 22 November 2026. It is not a limit.
2. **Each namespace creation writes each grant.** The rule of ADR 394 decision 1 applies to each role of the list. Each new namespace gets one stored grant for each role, with a creator and a time. A person can list, audit and revoke each grant.
3. **The purge of deleted profiles is the sixth role.** `housekeeping-profile-purge` holds only `profile:purge`. No other built-in role holds `profile:purge`.

## Consequences

- A new housekeeping purpose that acts inside a namespace needs no new ADR for its role. It needs its principal, its action, its role and the grant at each namespace creation.
- The guide of the principals lists each housekeeping principal and its grants.
