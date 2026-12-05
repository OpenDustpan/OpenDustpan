# 406. Dusty: the ends of a session, change order drafts and the audit of agent steps

Status: accepted · 2026-12-05. Records the decisions of the project owner of 5 December 2026 on the open questions D1, D2 and D3 of the Dusty work

Changed by:

- ADR 409 extends decision 11: the person who confirms a draft may also approve the change order.

Changes:

- Changes ADR 344 decision 2: a draft is a change order in the state `draft`. No review rule, approval, apply or gate treats it as a change order until a person confirms it.
- Extends ADR 380 decision 2: an entry with only `approvalID` set writes the block. `NewOrigin` accepts it.
- Extends ADR 354 decision 2: the installation setting of a confirmed phase is an enum with the values `finish-confirmed` (default) and `stop-now`.
- Extends ADR 402 decision 7: the stop reason, the start, the fresh sign-in and the denials. They apply at the end of an approval or a Dusty session.

## Context

ADR 402 (owner, 2026-12-05) moved Dusty from long delegations to short approvals in a Dusty session. It applies items 1 to 24 of the "Proposal" of [RFC 139](../rfc/0139-dusty-acts-on-short-approvals.md). The OpenSpec changes of milestone 10 then asked 16 questions that RFC 139 does not answer:

- D1, the ends: the stop reason of a run, who starts a session, and the shape of the setting of ADR 354 decision 2. Also a fresh sign-in, queued work, repeated denials and the roadmap text.
- D2, the drafts: where a draft lives, its actions and its life after the session. Also the confirm and the approval, the audit route and the error codes.
- D3, the audit: the reason of an agent step and an agent block with only an approval ID. Also a denial for an approval ID that names nothing.

ADR 344 (owner, 2026-11-07) decision 2 says:

> The draft is not a change order until a person confirms it.

Its "Consequences" leave the state, the action name and the audit entry to a later ADR.

ADR 380 decision 2 (owner) says:

> An entry with any of the seven fields set writes the block.

Today `audit.NewOrigin` refuses a block with only the approval ID.

The project owner answered all 16 questions on 5 December 2026. Three answers differ from the recommendation of the PM: D1-6, D2-1 and D3-3.

No tag shipped a Dusty session, a draft or an agent block, so the project needs no migration and no compatibility path (ADR 72).

## Decision

### The ends of an approval or a Dusty session (D1)

1. **A new stop reason `session-ended` (owner, 2026-12-05).** D1-1. A Dusty run gets the stop reason `session-ended` when its Dusty session ends. The causes are a sign-out, the idle timeout, the maximum length, the revoke of the token and an administrator. The audit entry of the stop names the cause. The reason `approval-ended` stays for a standing object (RFC 139 item 21).
2. **Who starts a Dusty session (owner, 2026-12-05).** D1-2. A console session of the person or a personal access token of the person starts a Dusty session. A delegated token never starts one. The token family of an outside client is its own session (RFC 139 item 24). This keeps RFC 139 item 4, which ADR 402 decision 7 applies.
3. **The setting of a confirmed phase is an enum (owner, 2026-12-05).** D1-3. The installation setting of ADR 354 decision 2 has two named values:
   - `finish-confirmed` (default): a phase that the person confirmed finishes. No new phase starts.
   - `stop-now`: each phase stops at its next call, also a confirmed phase.

   The API shows the effective value. A later value is a new name, so a stored value does not break.
4. **An end needs no fresh sign-in (owner, 2026-12-05).** D1-4. The end of an approval, of an approval rule or of a Dusty session never needs a fresh step (ADR 385), in each setting. An end takes rights away and gives no new right.
5. **An end acts at once (owner, 2026-12-05).** D1-5. The transaction of the end does all of these:
   - It disables each standing object that the ended approval allowed.
   - It cancels the queued work that the ended object allowed.
   - It writes the audit entry of the end.

   A fenced sweep does the same work for an end by time: an expiry, the idle timeout or the maximum length. A phase that the person confirmed still finishes with `finish-confirmed` (decision 3).
6. **Each denial writes an entry, and a denial disables its trigger (owner, 2026-12-05).** D1-6. This differs from the recommendation of the PM: it adds the disable.
   - Each denied call of an agent step writes its own audit entry. The server does not merge denials into one entry for a period.
   - A denial of a call that a trigger or another standing object started disables that object at once.
   - The disable is an automatic action. It writes its own audit entry. The entry names who disabled the object, the cause and the audit entry of the denial.
   - The "why" answer of the disabled object names that entry.
7. **The roadmap names the confirmed phase (owner, 2026-12-05).** D1-7. Step 5 of the exit test of the Dusty milestone in `docs/roadmap.md` names the confirmed phase and the setting of decision 3. It writes "approval", not "delegation".

### Drafts and the confirm (D2)

8. **A draft is a change order in the state `draft` (owner, 2026-12-05).** D2-1. This differs from the recommendation of the PM. It amends ADR 344 decision 2. A draft is not a separate record. It is a change order in the new state `draft`. Until a person confirms it, these rules hold:
   - No review rule matches it, and no reviewer is requested for it.
   - The server refuses each approval, each verdict and each signature on it.
   - No plan job and no apply job of it starts, and no job asks for it.
   - No gate evaluates it, and no gate counts it.
   - No other feature reads it as a change order. Examples are a merge queue, a schedule, a limit of open change orders and the dependency order.
   - The list and the read routes show the state `draft` on each draft. A list filter on the state can select it or leave it out.
   - Each code path that reads a change order in the state `draft` and is not one of the draft routes refuses it. It fails closed with `access.denied`.

   The confirm moves the draft to the first state of a new change order (ADR 190 decision 7). The words of ADR 344 decision 2 apply to the state. A change order in the state `draft` is not yet a change order for any rule.
9. **The actions of a draft and of the confirm (owner, 2026-12-05).** D2-2. One action guards the draft write. `changeorder:confirm` on the namespace guards the confirm. The server still refuses the confirm when the person has no reach on a unit of the draft (RFC 139 item 2). An agent never holds `changeorder:confirm` (ADR 344 decision 3).
10. **A draft stays after its session ends (owner, 2026-12-05).** D2-3. A draft stays when the Dusty session or the approval that let Dusty write it ends. The person may confirm it after the end. The person is the proposer (RFC 121 decision 26).
11. **The confirm and the approval are two acts (owner, 2026-12-05).** D2-4. The confirm makes the change order. An approval is a separate act with its own audit entry. The confirm does not count as an approval of any approval rule.
12. **The audit route of the confirm (owner, 2026-12-05).** D2-5. `GET /api/audit/entries` with a filter on the object shows that no apply came before the confirm. The route exists. This decision adds no route.
13. **The error codes (owner, 2026-12-05).** D2-6.
   - A draft write that the server refuses for access answers 403 `access.denied`.
   - An agent that tries to confirm answers 403 `access.denied`.
   - A denial entry that the server cannot write answers 503 with a new error code for a failed audit write. The call fails closed: the server does not do the step. The code `audit.entry-read-unavailable` names a read, so it does not apply.

### The audit of an agent step (D3)

14. **The reason of an agent step (owner, 2026-12-05).** D3-1. The reason of an agent step comes from the call. `audit.ValidateReason` accepts or refuses it as it is, with no other allowlist.
15. **An agent block with only the approval ID (owner, 2026-12-05).** D3-2. The grant, the expiry and the revoke of an approval have an approval ID and no agent run. `audit.NewOrigin` accepts an agent block with only `approvalID` set. Its test changes. This follows the words of ADR 380 decision 2: "An entry with any of the seven fields set writes the block."
16. **Unknown is different from malformed (owner, 2026-12-05).** D3-3. This differs from the recommendation of the PM. The owner wrote: "Unknown (which we can store) is different from malformed (which does not flush the ID)."
   - **Unknown.** A value that has the format of an approval ID, but names no approval, is stored in the denial entry. The entry says "unknown approval".
   - **Malformed.** A value that does not have that format is not stored in the entry, also not in part. The entry says "malformed approval ID".
   - Each case has its own test. Each test sends its input directly to each layer, as if every other layer failed.

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- Kubernetes names the cause of each stop of a Job, and uses named values for a policy, for example `restartPolicy` (decisions 1 and 3).
- GitHub and Google let a user revoke a token or a session with no new authentication (decision 4).
- AWS STS applies the revoke of a role session to each later call at once (decision 5).
- AWS CloudTrail logs each denied call (decision 6).
- A GitHub draft pull request is a pull request in a draft state. Review requirements and merges do not apply to it until it is ready (decision 8).
- GitHub needs one write permission to mark a draft ready. An author cannot approve their own pull request (decisions 9 and 11).
- AWS CloudTrail `LookupEvents` filters by resource (decision 12).
- Google Cloud API errors use one `PERMISSION_DENIED` for an authorization refusal and `UNAVAILABLE` for a backend failure (decision 13).
- The OWASP Logging Cheat Sheet says not to log untrusted data without validation (decision 16).

## Consequences

- The OpenSpec changes of milestone 10 take these answers. Another change of the PM updates them.
- `changeorder.State` gets the state `draft`. Each layer refuses a `draft` change order outside the draft routes: the port adapter, the service and the HTTP handler. Each layer has its own table of hostile cases.
- The glossary gets the stop reason `session-ended`, the state `draft` of a change order and the two values of the setting of decision 3.
- The error catalog gets one code for a failed audit write.
- `audit.NewOrigin` and its test change for decision 15. The denial entry has two texts for decision 16.
- The roadmap step 5 changes in the same pull request as this ADR.

## Open conflicts

These ADRs are not amended here. The owner decides each one:

- ADR 190 decision 7 says: "A change order has one of nine states (`changeorder.State`)." Decision 8 adds a tenth state, `draft`.
- ADR 196 and ADR 197 use the word "draft" for the draft of a review: the threads before a submit. ADR 197 lists "`GET`, `PUT`, `DELETE /api/change-orders/{ns}/{id}/draft` | `changeorder:comment`". A change order in the state `draft` gives the word a second meaning. The glossary must tell the two apart, or one gets a new name.

## Not decided here

- The name of the action of the draft write, and the name of the new error code of decision 13. The OpenSpec change gives them.
- The key of the installation setting of decision 3.
- Who can cancel or delete a draft, and when an old draft expires.
- Whether a list shows drafts by default (decision 8).
