## Why

Issue: #4128.
Roadmap: [Dusty](../../../docs/roadmap.md), line 741. The decisions below replace the delegation model there.

A developer wants Dusty to repeat one action on one stack for two hours.
They need to see what survives sign-out and which grant allowed each call.
This draft replaces the [withdrawn proposal](../person-delegates-dusty/proposal.md)
for #4128. Implementation stays parked. All implementation tasks stay open.

1. From the API, start a conversation with a console session or a personal
   access token. List own sessions and inspect the effective limits. If the
   credential is ineligible, sign in as the person.
2. In the console, inspect the server summary, action, target, effects and
   expiry before answering. The default is one use. For two hours, check
   the displayed cap and the warning that other arguments can match.
   If refused, inspect the effective policy before asking again.
3. List live approvals, end the session and check which approvals remain.
   If a step stops or a grant is missing, use `GET /api/audit/entries` to
   inspect the cause. The future guide must show this path from the API
   and explain which acts require the person's console session. A personal
   access token can start a session but cannot answer a request.

## What changes

Add the [Dusty session and approval contract](specs/dusty-approval/spec.md).
The [design](design.md) separates proposed defaults from recorded decisions.
Keep the run, audit adapter, confirmation, revocation and review work in
their own changes. Exclude long delegation, outside clients and standing
approval creation. The 30/90-day pair in 402 D4 belongs only to standing
work and outside token families.

On main at `6726d8f8b`, `rg -n 'approval-ended|approval-unavailable|DustySession' -g '*.go' .`
prints nothing. [Run](../../../internal/agent/agent.go#L186) and the
[audit response](../../../internal/api/audit/audit.go#L194) show the gap.
The response still names field seven `delegationID`. See the separate
[run](../dusty-run-names-delegation/) and [audit](../every-step-audited/) proposals.

## ADR check

Follow the [index](../../../docs/adr/INDEX.md) through ADR 442. The quoted
decisions below are owner-tagged. The PM set the hours bounds in 402 D3.

- [354 D4](../../../docs/adr/0354-agent-principals-delegation-and-the-kind-agent.md)
  says “The default is "on"” for typed confirmation.
  [380 D1](../../../docs/adr/0380-the-delegation-in-the-agent-block-of-an-audit-entry.md)
  requires “seven fields in this fixed order”. Both now apply with 402 and 406.
- [402 D1–8](../../../docs/adr/0402-dusty-acts-on-short-approvals-not-on-long-delegations.md)
  says “"Allow once" is always offered.” For hours, “It matches the same action on the same object, by the stable ID of the object”.
  D5 says “The seventh field is `approvalID`.” D7 takes items 1–24 of
  [RFC 139](../../../docs/rfc/0139-dusty-acts-on-short-approvals.md) with the
  overrides in D1–6. D8 ends always on disable or loss of the namespace grant.
- [406 D1–6, 11, 14–16](../../../docs/adr/0406-dusty-session-ends-change-order-drafts-and-the-audit-of-agent-steps.md)
  extends 402 D7. “A delegated token never starts one.” “Each denied call of
  an agent step writes its own audit entry.” “The grant, the expiry and the
  revoke of an approval have an approval ID and no agent run.”
- [409 D12](../../../docs/adr/0409-profile-refs-views-ownership-rule-entries-server-grants-upgrade-offers-and-drafts.md)
  extends 406 D11. The same person may do both. “The confirm and the approval
  stay two steps, and each step writes its own audit entry.”
  [410](../../../docs/adr/0410-ownership-rules-no-match-entry-limit-source-kind-and-enforce-mode-authentication.md)
  extends only 409 D6 on ownership rules.
- [385 D2](../../../docs/adr/0385-a-fresh-step-is-opt-in.md) says “When the setting is off, the server asks a person for no fresh authentication.”
  [431](../../../docs/adr/0431-a-destroy-approval-accepts-a-machine-only-when-named.md)
  narrows machine job approval to “only when the approval requirement names its principal by stable ID”.
  That separate job check grants no right to answer Dusty.
- [442 D1–4](../../../docs/adr/0442-an-hours-approval-is-an-object-of-its-own.md)
  extends 402 D3. “An hours approval is not an approval rule with an expiry.”
  “The step does not go to `ask`”.

## Decisions of the lead

The rules without a mark in this change come from the decisions in "ADR check".
The lead decided these points on 2026-12-22:

- Only the messages and the answers of the person count as activity. A session
  must not stay open because Dusty works. RFC 139 item 5 says only "no activity".
- The server refuses the whole selection of a batch when one selected step
  changed. The steps can depend on each other, and the person approved them
  together. The refusal names the changed step. It offers the new selection in
  one step. RFC 139 item 10 does not cover this case.
- The lead agrees to the new capability `dusty-approval`. The withdrawn proposal
  required this agreement.

## Tests and contracts of the implementation

Each scenario describes behavior that main does not have: the search in "What
changes" finds no session and no approval of Dusty on main. So each scenario
can fail on main. [Tasks](tasks.md) 1.2, 1.3 and section 2 map each scenario to
a named test, and require the failure on main and the concrete interface
contracts before the code.

## Out of scope

- Outside clients. ADR 402 decision 6 (owner) gives them this model, with the
  token family as the session. They need a change of their own: #5597.

## Open questions

Open questions: none.

- Does "no expiry" need separate permission? The owner clarified ADR 402
  decision 2. “Permit no expiry unless an administrator sets a finite cap.”
  The default choice for always is seven days. The 30 days in RFC 139
  item 13 is a choice, not a default cap.
- Can an hours approval use the same rule? ADR 442 requires a separate
  object with a fixed expiry. The owner confirmed this on 2026-12-31.
- Does this restore any delegation work? The owner closed the
  [withdrawn questionnaire](../person-delegates-dusty/proposal.md#open-questions)
  on 2026-12-31. Only the applicable client contracts keep those answers.
