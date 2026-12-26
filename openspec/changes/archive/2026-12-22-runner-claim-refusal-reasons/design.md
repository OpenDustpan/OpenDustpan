# Design

The three reasons use the count, the limit and the audit entry of `step-user-refused`. A release with one of them has no exit code and no refusal code.

Decisions:

- **One count for all reasons.** A phase that fails for a different reason each time still ends after three claims.
- **The job names the last reason only.** The audit log has the reason of each release. The text comes from a fixed list, never from the runner.
- **A runner that stops does not count.** It sends another text, for example `runner-stopping`. The phase itself has no fault.

Limit: the count does not know which runner refused. One host with a fault can fail a phase that another host could run. The check of a host before each poll makes this less likely.
