---
version: 1
---

Issue: #1158. Follow-up to machine-approvals task 5.2. Draft for review.

## Why

An installation administrator wants to turn on fresh authentication without surprising the team waiting to approve a job. Before saving, the administrator needs two counts in the confirmation dialog. Afterwards the unit owner needs to know which approval now needs a fresh step. A team affected by another global or shared setting needs the same explanation.

Read the effective value and revision as in docs/guides/settings.md. On a stale revision (412), read again and repeat the preview. On 403, ask an administrator with the settings read action to run:

```sh
curl -fsSi -H "Authorization: Bearer $DUSTPAN_TOKEN" "$DUSTPAN_URL/api/dustpan/v1/settings"
```

The Console and scripted clients must use the same calculation. The owner should be able to follow the notification to the affected unit and see the new rule.

## What Changes

Preview the effect of switching freshAuthEnabled in either direction. Send notices for shared and global settings that change how a team's rules or jobs behave. The preview concerns the switch. Delivery covers the wider class of changes in decision 10.

## ADR check

ADR 435 (owner, 19 December 2026) has no later amendment in docs/adr/INDEX.md. The current rule is ADR 435.

> 10. **A shared change shows its effect (owner, 2026-12-19).** Before the switch `freshAuthEnabled` changes, the dialog shows how many requirements and units the change affects. When a global or shared setting changes how the rules or jobs of a team behave, the owners of the affected units get a notification. The notification says what changed and what it means for them.

ADR 385 decision 2 (owner) says "When the setting is off, the server asks a person for no fresh authentication." The current rule is ADR 385 with ADRs 431 and 435. ADR 431 decision 2 (owner), extended by ADR 435, says "No approval accepts a non-person principal that the requirement does not name by stable ID." These constraints apply with either value of the switch.

## Open questions

- Settings and gate maintainers: define the identity of an inherited requirement for the count, the snapshot boundary for edits during preview and the treatment of jobs already waiting. Specify the authorization and safe aggregate for each scope.
- Notification maintainers: map every shared setting to the effective rule or job behaviour it changes. Define owner resolution for groups, units without an owner and ownership changes before delivery. Specify the channel, deduplication key and delivery failures, including operators who have no destination.
