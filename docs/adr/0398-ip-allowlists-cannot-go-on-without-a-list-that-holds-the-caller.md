# 398. IP allowlists cannot go on without a list that holds the caller

Status: accepted · 2026-12-05. Records the decision of the project owner of 5 December 2026, as the lead relayed

Changes:

- Extends ADR 219 decision 1: a lock that sets the IP allowlist feature to on needs a stored installation list.

## Context

The IP allowlist feature has one switch, the setting `ipAllowlist.enabled`. The static option `--ip-allowlists` is the lock of that switch (ADR 219). The spec of the feature says: when the feature is on and the installation list is empty, the server denies each address. A project manager wrote that rule. It was not an owner decision.

A second security review of the implementation found a lockout. With the lock set to on and no installation list, the server answers 403 to each credentialed request. This includes the bootstrap administrator and the PATCH that would store the list. The only recovery is a restart with the lock set to off. A PATCH that turns the switch on with a list that does not hold the caller's address has the same result.

ADR 219 lets a lock set a security switch to on or to off. It says nothing about the data that the switch needs. No other ADR or RFC line settles the empty list.

On 5 December 2026 the project owner chose option (b) of the decision queue: "refuse at the start and at the API write. The write refusal also covers a list that does not contain the caller's address. Fail closed and audit each refusal. Keep the runtime deny-all as a defense-in-depth layer."

## Decision

1. **The server does not start with the lock on and no list (owner, 2026-12-05).** The static layer can lock `ipAllowlist.enabled` to on. If the store then holds no installation list, the server refuses to start. The start error names the option `--ip-allowlists` and the setting `ipAllowlist.enabled`. It also gives the command that stores a list.
2. **The API refuses a write that gives "on with no list" (owner, 2026-12-05).** The API refuses such a write. In the result, the switch is on and the installation list is empty. Examples are a PATCH that turns the switch on, and a write that empties the list while the switch is on. The server stores no change.
3. **The API refuses a write that locks out the caller (owner, 2026-12-05).** The API refuses such a write. In the result, the switch is on and the effective installation list does not hold the address of the caller. That address is the client address of the gate. It is never a forwarded header from a peer that is not trusted. The server stores no change.
4. **Each refusal fails closed and has a record (owner, 2026-12-05).** A refused write gets a 400 answer with an error code. It also gets an audit entry with the caller, the scope and the reason. A refused start writes an error log line and exits with an error.
5. **Deny-all stays as a second layer (owner, 2026-12-05).** At run time, the switch can be on with an empty list. An example cause is a store that lost the list. Then the gate still answers 403 to each address. Decisions 1 to 3 do not replace this rule.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- GitHub Enterprise Cloud, "Managing allowed IP addresses for your organization". It says that you must add your current IP address, or a matching range, before you enable the IP allow list. Decisions 2 and 3 enforce the same precondition at the write.
- AWS IAM evaluates `aws:SourceIp` on each request: decision 5.

## Consequences

- The ip-allowlists spec replaces the requirement "Empty list of the installation" with the refusals of decisions 1 to 4. It keeps the run-time deny-all of decision 5 as a scenario.
- The change ip-allowlists-lock-record names the start refusal as the reason that a test with the lock on stores a list first.
- Each guard gets a test that sends hostile input to it directly. The guards are the start check, the API write check, the caller address check and the run-time gate.
