---
version: 1
---

Issue: #1158. Follow-up to machine-approvals task 5.2. Draft for review.

## Why

A namespace administrator wants a bot to approve a small update to a test unit. The same bot must leave a delete or a production change for another approver. Naming the bot alone does not express that difference. See the checks in pkg/job/machine.go and the rule examples in docs/guides/approval-rules.md.

In the Console, select a named machine on the requirement, set its limits and inspect which changes it can approve. Save the same rule through the approval API. If the approval is refused, compare the reason with the rule. For the namespace default, run:

```sh
curl -fsS -H "Authorization: Bearer $DUSTPAN_TOKEN" "$DUSTPAN_URL/api/dustpan/v1/namespaces/acme/approval-default"
```

Show the same example in the guide. The token creator can also choose a short lifetime and use the fresh step at creation. See docs/guides/access-tokens.md for expiry and sign-in errors.

## What Changes

Allow optional restrictions on an already named machine. A restriction can remove a candidate from one requirement. It cannot grant access, change a person's eligibility or relax another requirement. Include token creation and expiry in the administrator workflow.

## ADR check

ADR 435 (owner, 19 December 2026) has no later amendment in docs/adr/INDEX.md. The current rule is ADR 435.

> 8. **Limits of a machine approver are opt-in (owner, 2026-12-19).** A rule that names a machine can also limit it by: - units or namespaces - the kind of operation - changed paths, with the named path sets - what the plan does: resource types or addresses, no deletes, and a maximum number of changed resources. Two measures for the tokens are also opt-in: a fresh step to create a token, and short lifetimes. A small team never has to configure any of these. 9. **Examples, not defaults (owner, 2026-12-19).** The server has no built-in limits for a machine approver. The guide for approval rules gets a "best practices" section with example rules and the reason for each one.

ADR 385 decision 2 (owner) says "When the setting is off, the server asks a person for no fresh authentication." The current rule is ADR 385 with ADRs 431 and 435. ADR 431 decision 2 (owner), extended by ADR 435, says "No approval accepts a non-person principal that the requirement does not name by stable ID." These constraints apply with either value of the switch.

## Open questions

- Gate and runner maintainers: which trusted plan and source records supply complete path and resource facts for each tool? Define replacements, moves, unknown actions and the count of distinct changes. A missing fact cannot prove a limit.
- API maintainers: specify the rule shape, the stable references to units and path sets, the treatment of edits while a job waits and the denial codes. Check existing token settings against decision 8. Refer any proposal for a separate fresh step while the installation switch is off to the owner before changing ADR 385.
