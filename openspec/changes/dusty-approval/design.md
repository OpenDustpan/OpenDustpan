## Contract

This draft defines behavior only. It adds no route, exported type, schema or
CLI output. Keep those contracts in the implementation changes. Use stable
IDs throughout. A source reference identifies the sign-in or token without
storing the credential. The run, conversation and source have separate IDs.

### Boundaries

- Check the caller and requested scope before protected reads. Derive person
  and Dusty from authenticated state. Scope list, detail, decision, audit and
  why to current authority. Expose all hours fields to an authorized reader.
  A denial must not reveal whether another person's object exists.
- At the person's installation, construct a private `hoursApproval` with
  private fields for ID, authenticated creator, holder, Dusty, namespace,
  action, kind, object ID, scope `hours`, N, namespace grant ID, granting
  session, grant time, expiry and optional end (cause, time, actor). Accept
  only the answering person as creator and holder. Validate restored values
  too. With no rule selectors, this type cannot express a wildcard.
  [RFC 142 items 1–10 and outcome](../../../docs/rfc/0142-the-match-and-the-stored-form-of-an-hours-approval.md#outcome)
  give the detail. [ADR 442](../../../docs/adr/0442-an-hours-approval-is-an-object-of-its-own.md)
  records the owner's answers on the object, the unknown state and the
  separate use entry.
- A constructor cannot freeze time or grants. Read the approval, ends,
  effective policy and live grants together at use. Check before each
  protected read, write and dispatch, including durable retries. Serialize
  once consumption with the authorized transition and its audit. Check
  namespace writes under their fence. Recheck before external dispatch.
  An end after dispatch cannot recall a call already sent. Show that limit
  before approval. Keep the existing `depguard` boundaries and test removal
  of each runtime guard. This draft needs no call site rewrite.
- Match rules by catalog action or family (`read`, `propose`, `operate`),
  stable namespace or all reachable namespaces, and stable target or its
  type. An always answer creates only an exact action and object rule.
  Never derive policy from Dusty's text or tool output. Keep input
  provenance, fresh authentication and four-eyes checks separate. An agent
  cannot hold a fresh step. A draft still needs the person's confirmation.
- Use `ask` for every step at the lowest preset. At `reads` (default) only
  allowed-class reads run automatically. At `rules` also honor matching allow
  rules within the ceiling. Presets cannot override deny or ask rules.
  A prompt cannot replace missing authority. On denial explain the class,
  policy, rule or failure. Validate the call reason unchanged with
  `audit.ValidateReason`. Fail closed if audit fails.
- Keep the session and approval IDs on work. The
  [durable turn](../../../internal/agent/loop.go#L118) already checks the
  source. Retain that check. The [origin](../../../pkg/audit/audit.go#L218)
  and its HTTP projection need separate audit work. Preserve `agent/1`
  order, use only `approvalID` in slot seven and allow that field alone
  for lifecycle events. Count an hours grant once even when it records the
  answer. Keep the use entry distinct from the step.

### Proposed defaults for review

The lead decided the activity rule and the batch rule on 2026-12-22. The
[owner's answer](proposal.md#open-questions) sets the expiry choices for
always. The other choices are inferences for this draft.

- Count accepted person messages and answers as activity. Polls, retries
  and Dusty's own turns cannot keep a session open. At equality the deadline
  wins. Show both deadlines so the person can predict the first end.
- Start at once and one exact target. Show the wider match, changed argument
  risk and survival across sign-out before consent. Require a deliberate
  choice for each widening. Offer reusable scopes for read and propose
  within policy.
- For always, offer 1, 7 (default) or 30 days and no expiry. A finite
  administrator cap removes no expiry and each duration above the cap.
  If the cap excludes seven days, require a permitted selection. Never
  substitute a duration. If no choice remains, omit always. Check the
  effective cap again at grant. A failed read cannot establish that
  there is no cap. Even without a time limit, all revocation checks apply.
  Hours always require an expiry, with or without a cap.
- Check every selected step before accepting a batch. Refuse the whole
  selection if one step changed. Name the changed step and offer the new
  selection in one step.
  This keeps the server summary and actual consent together.

[RFC 139's comparison](../../../docs/rfc/0139-dusty-acts-on-short-approvals.md#research-how-coding-harnesses-control-autonomy)
documents Codex once and session choices and Claude Code deny before ask
before allow. The hours limit comes from 402. The
[OWASP transaction authorization guidance](https://github.com/OWASP/CheatSheetSeries/blob/master/cheatsheets/Transaction_Authorization_Cheat_Sheet.md)
(1.1, 1.5, 2.1, 2.3, 2.5–6) supports server-controlled evidence, explicit
consent and a final check against changed transaction data.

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
