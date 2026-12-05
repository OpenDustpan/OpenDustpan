# 404. Groups hold only principals, and the installation sets the inactivity period

Status: accepted · 2026-12-05. Records two decisions of the project owner of 5 December 2026 on RFC 19 and RFC 20

Changes:

- Extends ADR 52 decision 2: a group holds only principals. A group cannot be a member of another group.
- Changes ADR 53 decision 6: the installation sets the inactivity period, and a namespace can only make it shorter.

## Context

[RFC 19](../rfc/0019-users-teams-roles.md) kept the question "Can a group be a member of another group?" open. ADR 52 decision 2 says that a group is a named set of principals. A lead decision of 2026-10-13 in the Outcome of RFC 19 says that groups do not nest. The access service on main reads one level of groups only. ADR 321 decision 6 gives the groups of a directory as a flat list.

[RFC 20](../rfc/0020-access-tokens.md) kept the question "Do the maximum lifetime and the inactivity period belong to the installation, to a namespace, or to both?" open. ADR 53 decision 6 makes each part of the inactivity disable a setting of an administrator. It does not say where the setting lives. ADR 69 decision 2 answers the question for the maximum lifetime only. The installation sets it, and a namespace can set a shorter maximum for the tokens of its principals.

The owner answered both questions on 5 December 2026 with the recommendation of the PM.

No tag shipped a group membership or an inactivity setting, so the project needs no migration and no compatibility path (ADR 72).

## Decision

1. **A group holds only principals (owner, 2026-12-05).** A member of a group is a person, the owner of a service token or a workload. A group cannot be a member of another group. The server refuses a membership that names a group. The access check reads the groups of the caller on one level and follows no chain of groups.
2. **The installation sets the inactivity period (owner, 2026-12-05).** The inactivity period of ADR 53 decision 4 is a setting of the installation. A namespace can set a shorter period for the access tokens of its principals. A namespace cannot set a longer period. This is the same shape as the maximum lifetime of ADR 69 decision 2.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- GitHub organizations give one level of teams for a repository permission. Google Cloud IAM and Azure RBAC allow nested groups, and their docs explain how to trace the access through the chain. Decision 1 keeps the answer to "why can this principal do this" to one grant and one group.
- PCI DSS v4.0.1 requirement 8.2.6 gives 90 days of inactivity for user accounts as a maximum. An organization can apply a shorter period. Decision 2 lets a namespace apply a shorter period and never a longer one.

## Consequences

- RFC 19 and RFC 20 record the answers in their Outcome sections.
- A directory group that holds other groups still gives a flat list of principals (ADR 321 decision 6). The membership has the source of the directory.
- A change that resolves parent groups or a chain of groups follows decision 1. The OpenSpec change `group-guard-count-forbid-exemptions` drops its parent chain and its cycle case.
- The token policy of the API shows the effective inactivity period of the installation. A namespace setting shows its own value and the effective value for the namespace. A request for a longer period than the installation period gets a refusal. The server does not clamp it.
- Decision 2 names the period of access tokens. Whether a shorter namespace period also disables a user account of that namespace (ADR 215) stays open in RFC 20. A user account belongs to the installation by default (ADR 52 decision 1).
- No OpenSpec change builds the namespace setting yet. The change `token-life-cycle-expiry-email-token-expiry-enforcement` reads the installation period only and agrees with decision 2.
