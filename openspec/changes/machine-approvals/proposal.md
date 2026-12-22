---
version: 1
---

Issue: #1158 (the machine part).

Split from the change `several-approval-requirements-one-change`. That change keeps the matching of several requirements and the users, unit owners, fresh windows and `unless` parts. This change holds owner decision 7 of 2026-11-20: a non-person principal may approve a job approval. ADR 435 and ADR 431 record the decisions of the owner.

## Why

**Persona: platform engineer.** A platform team runs a release bot as a service principal. The team wants the bot to approve a low-risk job, such as a plan in a sandbox namespace, after the checks of the team pass, so that no person waits at a screen. The team also wants to keep four-eyes for each other job. Today the rule cannot say which token may approve. Main lets any credential that holds `job:approve` approve, and ADR 225 decision 7 says that no token approves. The team needs one rule that names the bot, and that stays closed for every other token.

The user path this change must make work:

1. **API.** An administrator names the service principal in an approval rule or an approval default, in the field `machineIds` of `approvers`, by its stable principal ID.
2. **API.** A person starts a job that the rule guards. The job waits in `awaiting-approval`.
3. **API.** The service principal sends `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals` with `{"verdict": "approve"}` and its access token. The approval fills one slot, and the audit entry and the job response mark it as a machine approval.
4. **Docs page.** `docs/guides/approval-rules.md` has one section on `machineIds`: who may approve with a token, the conditions, best practices with example rules, and the one command to list the entries.

Errors the person may hit, and the one command that helps. Each row is added by this change:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| 403 on an approval by a service principal that no rule names | The rule does not name this principal in `machineIds`. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| 403 on an approval by a token whose requirement sets a fresh window | A machine gives no fresh step, so it fills no requirement that has a window. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| 403 on an approval of a job that the same principal started | A machine never approves a job that it started. | `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` |
| The save of a rule that names a principal by name | The save fails with `gate.ErrInvalid`: `machineIds` holds stable IDs. | `GET /api/server/namespaces/{namespace}/principals` |

Evidence for the claims above:

- Main follows neither ADR fully. `checkApprover` refuses an agent and a subject that the policy does not count, and nothing else by kind (`pkg/job/service_approve.go:208`). `ActsAsPerson` exists (`pkg/identity/identity.go:136`), and the job code does not call it. So a service principal, a job token and an access token that hold `job:approve` approve a job today.
- The starter refusal reads `StartedBy` and `AllowSelf` only (`pkg/job/service_approve.go:225`, `pkg/job/gate.go:266`). The job holds `StartedBy` (`pkg/job/job.go:456`).
- A token record has `CreatedBy` (`pkg/accesstoken/accesstoken.go:159`). A principal record has no creator or owner field (`pkg/principal/principal.go:180`).
- `Approvers` has no field for a non-person (`pkg/gate/rules.go:147`). The stored approval has no mark of the credential (`pkg/job/gate.go:172`), the decision record has none (`pkg/gate/record.go:91`), and the audit entry has `TokenID` and `PrincipalKind` (`pkg/audit/audit.go:437`).
- The credential kind is on the principal: `Credential` (`pkg/identity/identity.go:75`). `ActsAsPerson` is true for the access token of a person, so it cannot be the test of this rule. The test is the credential and the kind.

## What Changes

ADR 435 and ADR 431 hold the decisions. This change lands in two parts. Part 1 is the basic rule: an approval accepts a machine only when the requirement names it by stable ID. Part 2 adds the save-time refusals, "humans only", eligibility and the marks of a rule.

- `pkg/gate/rules.go`: `Approvers` (`:147`) gets `MachineIDs`, a list of principal IDs (prefix `prn-`). The config service checks at save that each ID is a stored principal of kind `service` or `person`, and refuses a name with `gate.ErrInvalid`. `groups`, `users` and `unitOwners` never admit a non-person.
- `pkg/job/gate.go`: `Gate` gets `MachineIDs`. `Approval` (`:172`) gets `Machine bool` and `Credential`. The job body codec keeps them, so no SQL baseline changes. The client never sets them.
- `pkg/gate/jobgate/jobgate.go`: `gatesOf` copies `MachineIDs` to the gate.
- `pkg/job/service_approve.go`: `checkApprover` (`:208`) classifies the request by credential and kind. A person in a session keeps the checks of main. An access token of a person, or of a service principal, passes only when the ID of the principal is in `MachineIDs` of the gate. A job token, a trust token and an agent are refused. A machine approval ignores `AllowSelf` and `authorMayApprove`.
- `pkg/job/service_approve.go` (`checkApproval`, `:83`): `For` of a machine approval holds only the gates that store no fresh window. When no gate is left, the approval is refused.
- `pkg/job/match.go`: the matcher counts an approval with `Machine` true only on a gate that has `MachineIDs` that hold the subject and no stored window (fail closed on a stored approval from a restored backup).
- `approvalEntry` (`:391`) writes the changes `machine` and `credential`. `Signature` (`pkg/gate/record.go:91`) gets `Machine bool` and `TokenID`. A refusal of a machine approval writes an audit entry of the outcome `denied` with the cause.
- `internal/api/jobs/serve.go` and the approval rule routes: the field `machineIds` of `approvers`, and `machine` on `approvals[]`. The API description and the clients are generated again.
- `docs/guides/approval-rules.md`: the section on `machineIds`.

- Part 2: `Approvers` gets `HumansOnly`. When it is on, no machine fills the requirement, at the service and at the matcher.
- Part 2: the save of a rule or a default that holds both `machineIds` and `freshAuthSeconds` fails with 422. The error names the requirement and the fix.
- Part 2: the job response and the rule response show, for each requirement, which machines may fill it and why not. They mark a rule that machines alone can satisfy.
- The audit entry and the stored approval mark an approval through a token that the starter of the job created. The server allows it.

Out of scope:

- The opt-in limits of a machine approver: units or namespaces, the kind of operation, changed paths and what the plan does (ADR 435 decision 8). They get their own change.
- The effect of the switch `freshAuthEnabled` in its dialog, and the notification to the owners of the affected units (ADR 435 decision 10). They get their own change.
- Change orders and profile drafts. `changeorder:approve` and `profile:approve` keep ADR 225 decision 7.
- A job token, a trust token of a workload and an agent. They stay refused (no owner decision, ADR 103 decision 7, ADR 128 decision 10, ADR 299 decision 35, ADR 385 decision 7).
- Rejection. Any holder of `job:approve` may reject, as on main and as `several-approval-requirements-one-change` records.
- A creator field on the principal record. No decision asks for it.
- The matching of several requirements, users by ID, unit owners, fresh windows and `unless`. They stay in `several-approval-requirements-one-change`.

Depends on:

- `several-approval-requirements-one-change`. This change reads `Gate.Name`, `Approval.For`, the matcher in `pkg/job/match.go`, the gate list `UserIDs` of task 5.1 (the same save check and the same "no ID counts no one" row) and the fresh window of each gate of task 5.4. Task 5.4 and the machine rule touch the same lines of `checkApproval` (`pkg/job/service_approve.go:83`), so this change starts after task 5.4 is on main.
- ADR 435, which follows RFC 134.

## Owner decisions folded in

Owner decision 7 (owner, 2026-11-20). A non-person principal (a service principal, or the access token of a person) may approve a job approval under four conditions:

1. **Named by stable ID.** The approval rule names it explicitly by stable ID. A group, or `job:approve` alone, does not count.
2. **No self-approval.** It never approves a job that it started or authored.
3. **No fresh window.** It cannot meet a requirement that sets a fresh window.
4. **Marked.** The audit entry and the decision record mark the approval as a machine approval.

## Usability

- A rule shows its machine approvers in `machineIds`, so an operator sees who may approve with a token without reading code.
- A refused machine gets the cause, not a general 403: not named, a window, or the starter.
- A person can end the path at once: remove the ID from the rule, or revoke the token. The audit entry names the token.
- The job response shows `machine: true` on an approval, so a reviewer sees that no person decided at a screen.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- `checkApprover` refuses an agent (`a.Agent != ""`, `pkg/job/service_approve.go:209`) and a subject that the policy does not count. It does not read the kind or the credential (`:208`).
- The starter is refused when no gate sets `AllowSelf` (`pkg/job/service_approve.go:225`). `Gate.counts` does the same (`pkg/job/gate.go:266`).
- A rejection by any holder of `job:approve` rejects the job (`pkg/job/service_approve.go:251`).
- `Principal.Credential` is empty or one of the credential kinds. An empty credential counts as an access token (`pkg/identity/identity.go:75`). `ActsAsPerson` is false for a job token and a trust token only (`:136`, `:137`).
- `FreshAuth` is `Set` and `Seconds` on a requirement (`pkg/gate/rules.go:77`).

## ADR check

Each quote is copied from the file in `docs/adr/` on main at `331a87f544490e1ab08625d6a7ce75d28ab4393b`. The "Changed by" chains come from `docs/adr/INDEX.md`, and `rg` over `docs/adr` and `docs/rfc`.

**ADR 225: Approval rules, approval defaults and ownership rules** (owner-tagged: decisions 4 and 6).

- Decisions that apply: 6, 7.
- Changed by: ADR 286 changes (the words catalog and promotion, no effect on decision 7); ADR 299 changes decisions 1, 7 and 12 ("`authorMayApprove` does not apply to a review request, mode 1 counts reviews on the Git host, and the binding level replaces signature carry-over"; no rule on the kind of principal that approves a job); ADR 385 changes decision 5, not decision 7. No ADR changes decision 7 for the kind of the approver. Current rule: this ADR, with ADR 286, 299, 385.
- Quote (decision 7): "An eligible approver of a requirement holds the approve action of the object (`changeorder:approve`, `job:approve` or `profile:approve`) and is in the `approvers` of its rule. An author is eligible only when `authorMayApprove` is `true`. An approver is a person in a session. A service principal, a job token and an access token never approve, also when they hold the approve action. An agent never approves (ADR 128 decision 10 stays)."
- Quote (decision 6, owner, from line 102): "... one change come from distinct people. The server assigns approvers to requirements with the bipartite matching of ADR 192 decision 6 ..."
- Effect: owner decision 7 changes the sentences "An approver is a person in a session." and "A service principal, a job token and an access token never approve, also when they hold the approve action." for a job approval. They hold for `changeorder:approve`, `profile:approve`, a job token, a trust token and an agent. A machine approval fills one slot, and one subject fills one slot (decision 6 extended).
- Conflict: none. ADR 435 changes decision 7.

**ADR 385: A fresh step is opt-in** (owner-tagged: decisions 1 and 2).

- Decisions that apply: 2, 3, 7.
- Changed by: none. Current rule: this ADR.
- Quote (decision 2): "With the setting off, an access token that holds the grant may approve a `destroy` (owner, 2026-11-15). The handler, the service and the store each read the same effective value. None of them keeps a rule of its own."
- Quote (decision 3): "An access token never gives one."
- Quote (decision 7): "ADR 354 stays: an agent never has a fresh authentication, and an agent holds no right that a person has. The setting removes the step for a person. It gives an agent no new action."
- Effect: the first sentence of decision 2 holds only for an access token that a rule names, and only for a requirement with no stored fresh window (ADR 431 and ADR 435 decision 5). The second and third sentences, and decisions 3 and 7, stay.
- Conflict: none. ADR 431 and ADR 435 change decision 2.

**ADR 362: Owner decisions of 8 November 2026** (owner-tagged: decision 1, "Stable IDs").

- Changed by: ADR 363 extends decision 2. Current rule: this ADR, with ADR 363.
- Effect: `machineIds` holds stable principal IDs. A principal that someone removes and makes again has a new ID, so it never inherits the entry.
- Conflict: none.

**ADR 227: One fresh-authentication window** (owner-tagged: decisions 2 and 3).

- Changed by: ADR 301 extends decision 1; ADR 320 extends decision 1; ADR 339 extends decision 6; ADR 354 extends; ADR 373 extends decision 1; ADR 385 changes decision 3 and extends decision 2. Current rule: this ADR, with ADR 301, 320, 339, 354, 373, 385.
- Effect: a machine approval has no fresh step. It extends decision 2, the list of the steps.
- Conflict: none.

**ADR 378: The binding of an uploaded plan.**

- Quote (decision 4): "The person who uploaded a plan never approves it."
- Effect: the machine rule for an author of a plan reads the same record when the upload change adds it. Main has no author field on the job (`pkg/job/job.go`, `pkg/job/gate.go`, `pkg/job/service_approve.go`).
- Conflict: none.

**ADR 250: Defense in depth for security code.** Quote: "Every layer has its own test. The test sends hostile input directly to that layer, as if every other layer had failed." The design has a table of hostile cases for each layer.

Security change: each pull request of this change needs the Opus security review (rev2) on its exact head before it is queued.

## Open questions

Open questions: none

The owner answered each question (ADR 435 for 1 to 5, ADR 431 for 6):

1. A token that the starter created: allowed and marked. The server does not refuse it.
2. A stored window with the setting off: the stored value decides. The server also refuses the combination at save time.
3. Machines that fill every slot: allowed for each requirement, with a "humans only" toggle.
4. A token or a principal: the principal by stable ID. The audit entry names the token.
5. The field: a separate list `machineIds` on each requirement.
6. A `destroy`: a machine approves it only when the requirement names it.

Drafted by a Claude Sonnet agent from RFC 134 and the task table of `several-approval-requirements-one-change`. Every path and line was read on main at `331a87f544490e1ab08625d6a7ce75d28ab4393b`.
