## Why

**Persona: operator.** An operator reads the decisions to learn which approver can approve a destroy, what a job token can read, what milestone 9 delivers, and how a proxied sandbox reaches the job proxy.

The project owner decided four groups of open questions on 19 December 2026. No ADR held these decisions, so the decision record did not match the owner rules.

## What Changes

- ADR 431: a destroy approval accepts a machine only when the approval requirement names it. It changes ADR 385 decision 2 (question 6 of RFC 134).
- ADR 428: a unit job token and a discovery job token may make the two read-only start-up organization reads of OpenTofu, for the organization of the job only. The right is a stored grant that the API, the console and the docs show. It changes ADR 401 decision 3 and ADR 100 decision 20.
- ADR 429: milestone 9 keeps its goal (run-all on runners) with one environment per operation, and gets a new exit test. It changes ADR 304 decision 3 and extends ADR 416 decision 4 (question 1 of RFC 145).
- ADR 430: the sandbox of a claim with proxy rules has no network. A mounted Unix socket (gVisor) or a vsock port (Firecracker) carries the proxy traffic. Firecracker boots an upstream longterm kernel that CI builds. Two runner-only packages in `pkg/` carry no stability promise. It changes ADR 330 decision 2, ADR 137 decisions 4 and 6, and ADR 272 decision 4.
- The earlier ADRs get the reverse "Changed by" items. `make adr-index` and `make adr-decisions` regenerate `docs/adr/INDEX.md` and `.repowise/decisions.yaml`. `docs/roadmap.md` gets the new milestone 9 exit test.
- No code and no behavior change. The OpenSpec change `job-proxy-sandbox-isolation` carries the work for ADR 430.

## ADR check

- ADR 385 decision 2 carries an owner date (2026-11-15). The owner changed it in person on 19 December 2026, so the change does not need an RFC.
- ADR 401 decision 3, ADR 304 decision 3, ADR 330 decision 2, ADR 137 decisions 4 and 6, and ADR 272 decision 4 change only with the owner decisions of 19 December 2026 that each new ADR quotes.

## Open questions

Open questions: none. Considered: "Is decision 1 of ADR 430 final?" No. The owner called it the tentative design and is open to a better one, and ADR 430 says so. A later change to it needs a new owner decision. "Do the changes need a migration?" No: the owner said that no tag and no user exist, so the change can break the old behavior.
