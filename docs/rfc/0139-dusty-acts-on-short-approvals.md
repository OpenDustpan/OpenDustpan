---
rfc: 139
title: Dusty acts on short approvals, not on long delegations
status: accepted
created: 2026-12-05
---

# RFC 139. Dusty acts on short approvals, not on long delegations

Status: accepted. The project owner accepted this RFC on 2026-12-05 as [ADR 402](../adr/0402-dusty-acts-on-short-approvals-not-on-long-delegations.md). See "Outcome".

## Problem

ADR 354 accepted RFC 121: a person gives Dusty a **delegation**, a stored record with a mode (`read`, `propose` or `operate`), a scope and a lifetime of 30 days by default and 90 days at most (RFC 121 decisions 11 to 15, ADR 354 decision 3). Each Dusty run names a delegation. A write that the mode holds becomes a held request, and "There is no 'do not ask again'" (RFC 121 decision 23).

On 2026-12-05 the owner asked for a new design, not a revision of the old questions:

- "idk if we should have long-lived delegations. I think it would make more sense for these to be short lived like tool calls in e.g. a coding harness."
- "I think we should look at how coding harnesses do it. Users/admins can set autonomy levels or per tool call settings."
- "As for the timing, the usual options are `allow always`/`allow for the session`/`allow once`."
- "Eh for lifetimes I am open to more granular settings/recommendations I'm just describing how it usually works in a coding harness."

So the question: how does a person approve what Dusty does, for how long, and how does an administrator limit it? The answer must keep the rules of `CLAUDE.md` "No magic": each permission is a stored grant or a stored rule that a person can list, audit and revoke, and each automatic action has a record.

None of the M10 changes that build on the delegation has shipped. No tag shipped a delegation, so no migration is needed (rule of `CLAUDE.md`, "APIs").

## Research: how coding harnesses control autonomy

Read on 2026-12-05 from the primary docs. A fact from source code, not docs, says so.

| Harness | Levels | Rules and order | Answers at a prompt | Administrator ceiling |
| --- | --- | --- | --- | --- |
| Claude Code | Six modes: `default`, `acceptEdits`, `plan`, `auto` (a classifier checks), `dontAsk`, `bypassPermissions` ([permissions](https://code.claude.com/docs/en/permissions), [modes](https://code.claude.com/docs/en/permission-modes)) | `Tool(specifier)`. "Rules are evaluated in order: deny, then ask, then allow." "If a tool is denied at any level, no other level can allow it." | Yes; "Yes, and don't ask again". For a shell command that is "Permanently per repository and command", stored as an allow rule; for a file edit, "Until session end". `/permissions` lists and removes rules. | Managed settings: "Nothing in your own settings files or `--settings` overrides a managed key" ([settings](https://code.claude.com/docs/en/settings)). `allowManagedPermissionRulesOnly` makes managed settings the only source of rules ([managed settings](https://code.claude.com/docs/en/managed-settings)). A user can lock themself out of bypass mode. |
| Codex CLI | An approval policy (`on-request`, `never`, `granular`) and a sandbox mode (`read-only`, `workspace-write`, `danger-full-access`) ([config reference](https://learn.chatgpt.com/docs/config-file/config-reference.md), [approvals](https://learn.chatgpt.com/docs/agent-approvals-security)) | `prefix_rule(pattern, decision)` with `allow`, `prompt` or `forbidden`. "Codex applies the most restrictive decision when more than one rule matches" ([rules](https://learn.chatgpt.com/docs/agent-configuration/rules)) | A permanent approval is written to `~/.codex/rules/default.rules`. Source code, not docs: once, "for this command in this session", "for this conversation", "in the future". | `requirements.toml`: "admin-enforced constraints that users can't override", "Local configuration can't relax a managed denial" ([managed configuration](https://learn.chatgpt.com/docs/enterprise/managed-configuration)) |
| Cursor (its docs now redirect to docs.grok.com) | Auto-review (a classifier, the default), Allowlist, Run Everything ([run modes](https://docs.grok.com/build/agents-window/agent/security/run-modes.md)) | Allow lists in `permissions.json`; no deny list ([permissions](https://docs.grok.com/build/agents-window/reference/permissions)) | Not documented | "Team settings take precedence over individual and project configuration." |
| Aider | No modes; flags such as `--yes-always` ([options](https://aider.chat/docs/config/options.html)) | None | Yes, No, All, Skip all. Source code: "Don't ask again" stores a **no** in memory for the run. Each edit is a Git commit, and `/undo` reverts it ([git](https://aider.chat/docs/git.html)). | Not documented |
| Cline | Nine auto-approve toggles and YOLO mode. "The model marks each command with a requires_approval flag" ([auto-approve](https://docs.cline.bot/features/auto-approve)) | "The CLI has no allow or deny list for shell commands" ([CLI reference](https://docs.cline.bot/cli/cli-reference.md)) | Not documented | `"yoloModeAllowed": false`: "Users cannot enable YOLO Mode even in their local settings" ([YOLO mode](https://docs.cline.bot/enterprise-solutions/configuration/infrastructure-configuration/control-other-cline-features/yolo-mode)) |
| GitHub Copilot | `manual`, `assisted`, `allow-all` ([managed settings](https://docs.github.com/en/copilot/reference/enterprise-managed-settings-reference)) | `allow`, `ask`, `deny`, "deny > ask > allow"; "The effective `allow` list is the intersection of all sources that declare one." | A managed `ask` rule is not satisfied by "previously persisted grants" | "A "disable" set by any layer takes effect and cannot be relaxed." |

What the sources agree on:

1. **Three levels of answer**: once, for the session (or the conversation), always. "Always" is a stored rule that the person can list and remove.
2. **Deny, then ask, then allow.** A deny at any level wins. Specificity does not change the order.
3. **An administrator tier that only tightens.** A person can make it stricter, never looser.
4. **Named levels as presets** over the same rules.
5. **No time-boxed approval** ("allow for 2 hours") in any documented harness. The only timer is in Claude Code: a two-minute countdown that **denies** a critical removal when nobody answers.
6. **Records are weak.** Hooks, an opt-in telemetry event, Git commits. No harness documents an audit of each approval.

Where OpenDustpan must differ:

- Each harness enforces on the client, and "a developer who is an administrator on the machine can edit the managed source itself" (Claude Code managed settings). OpenDustpan enforces each rule on the server.
- Rules on command text failed in the harnesses: Cline leaves "safe" to the model, and rules on shell prefixes have many published bypasses (RFC 121, "Agent harnesses"). OpenDustpan rules match typed catalog actions and stable object IDs only (RFC 121 decision 21 stays).
- A model classifier never decides an allow. The never class of RFC 121 decision 20 stays.
- Every approval and every rule is a stored, audited object (point 6 above is the gap we close).

## Options

### Option A: do nothing

Keep the delegation of ADR 354. Cost: the owner does not want long-lived delegations. A delegation of 30 to 90 days is a standing authority that a person forgets. Each held write asks again with no "do not ask again", so a person who works with Dusty for an hour confirms the same kind of action many times.

### Option B: shorter delegations

Keep the delegation, with a lifetime in hours. Cost: the same consent page and the same mode for each new delegation, and still no answer to the repeated prompts. It does not follow the owner's model.

### Option C: approvals for each action, with three scopes (the proposal)

No delegation record. Dusty proposes an action, the person approves that exact action, and an approval can also cover the rest of the session or become a stored rule. An autonomy level and administrator ceilings set what is auto-approved. Cost: new objects (the Dusty session, the approval, the approval rule, the policy), and six M10 changes go back to the spec factory. It gives: no standing authority by default, the familiar harness model, and a record for each step.

### Option D: a model classifier auto-approves

Cursor and Claude Code `auto` use a classifier. Cost: an allow that a model decides is not a stored grant, and no person can explain it. Rejected (the "No magic" rule).

## Proposal

Option C. Each numbered item is a proposed decision.

### What stays from RFC 121

1. **Stays:** the agent principal and its ceiling grants (decisions 1 to 8); the never class (decision 20): no scope, rule, level or administrator can allow a `never` action; policy never comes from what the agent reads, and rules match typed actions and objects (decision 21); the mark of untrusted input and the one path to `direct` (decisions 28 to 30); one confirmation for each job, bound to its plan (decision 24); four-eyes sees the person (decision 26); an agent never holds a fresh step (decision 27, ADR 385 decision 7); the typed confirmation for a destroy or a replacement (ADR 354 decision 4); a confirmed phase finishes after a revocation (ADR 354 decision 2), with "revocation" read as the end of the approval or the session.
2. **The effective reach of a Dusty step** stays the intersection of the person's reach, Dusty's ceiling and the approval that covers the step (RFC 121 decision 18). An approval never adds reach. It is not an act-as edge.

### The Dusty session

3. **A Dusty session** is the container of one conversation of a person with Dusty. It has a stable ID (ADR 362), the person, the console session that started it, a start time, the last activity and an end with its cause.
4. **It starts** only from a console session of the person, or from a personal access token (RFC 121 decision 9). A break-glass session cannot start one (RFC 121 decision 14).
5. **It ends** at the first of these, and the end writes an audit entry with the cause:
   - the person ends it,
   - no activity for the idle timeout (default 30 minutes),
   - the maximum length (default 8 hours),
   - the console session ends (sign-out or expiry) or the token is revoked,
   - Dusty is disabled or deleted,
   - the person is disabled, deleted, removed by SCIM or terminated by the identity provider (RFC 121 decision 16),
   - an administrator ends it.

   A new conversation starts a new session. A session never renews itself.

### The autonomy level and the rules

6. **The autonomy level of a person** is one stored setting with three values:
   - `ask`: ask for each action, reads too.
   - `reads` (the proposed default): a read action of the `allowed` agent class runs with no prompt; each other action asks.
   - `rules`: as `reads`, and an action that an allow rule matches runs with no prompt.

   The level is a preset over the rules, not a separate path. The audit names the level as the source of each auto-approved read.
7. **An approval rule** is a stored object with a stable ID, a holder (the person, or the installation or a namespace for a policy rule), an effect (`allow`, `ask` or `deny`), a match and an expiry. The match has three parts, all typed:
   - the action: one catalog action, or an action family (`read`, `propose`, `operate`);
   - the namespace: one namespace by stable ID, or all namespaces that the person can reach;
   - the object: one object by stable ID, or any object of the action's type.

   A rule never matches text: no command line, no path, no URL. A rule has a creator and a time. The person lists and deletes their rules. An administrator with `server:manage-access` lists and deletes each rule, and the access review exports them.
8. **The order.** For each step the server checks, in this order: the never class (deny), the administrator ceiling, deny rules, ask rules, allow rules, the autonomy level, and then the default: ask. The first match decides. Specificity does not change the order. A deny at any level wins.
9. **Fail closed.** An action with no agent class is `never` (RFC 121 decision 20). A rule or a policy that the server cannot read, or a match on an unknown action family, gives `ask`. When nobody can answer an `ask` (no live session, or scheduled work), the answer is `deny`, with an audit entry and the reason `approval-unavailable`.

### The approval

10. **Dusty proposes.** When a step needs an answer, the server stores an **approval request** (the held request of RFC 121 decision 23, renamed). It holds the session, the exact action, the object by stable ID, the full arguments and their digest (or the plan and its digest), a summary that the server computes, Dusty's text, the time and the state. Dusty can propose a small batch: at most 10 steps in one request, each with its own digest, and the person answers each step or the batch.
11. **The person answers** in a console session with no agent: allow or deny, and for an allow, one of the scopes below. Dusty can create a request and read its state. It cannot answer one.
12. **The scopes:**

    | Scope | What it matches | Lifetime | The audit and the "why" answer name | The administrator can turn it off |
    | --- | --- | --- | --- | --- |
    | Allow once (the default) | This one step: same action, object and argument digest, in this session. Single use. | Until used, or 15 minutes, or the end of the session | The approval ID, the person, the time | No. Once is always offered. |
    | Allow for the session | The same action on the same object in this session, any arguments. The page can widen the object to "any object of this type in this namespace". | Until the session ends | The session approval ID and the request that made it | Yes, for each action family. Default: off for `operate`. |
    | Allow always | Becomes an allow rule (item 7) of the person | Until the person deletes it, or its expiry (item 13) | The rule ID, its creator and time | Yes, for each action family. Default: off for `operate`. |

    A deny answer can also have the scope "for the session" or "always". A stored deny is never capped.
13. **Lifetimes.** The harnesses offer no time-boxed approval. We propose one: "Allow always" asks for an expiry from a short list (1 day, 7 days, 30 days, no expiry), and the administrator sets the longest one. The proposed default list ends at 30 days and the default choice is 7 days. The idle timeout and the maximum length of a session (item 5) are settings too. Open question 2 asks the owner.
14. **A destroy or a replacement of a stateful resource** is always "Allow once", with the typed confirmation (ADR 354 decision 4). No session approval and no rule covers it.

### The administrator ceiling

15. **One stored agent policy** for the installation (RFC 121 decision 19, recast), and one for each namespace. It sets:
    - the highest autonomy level that a person can pick,
    - which scopes each action family offers,
    - the longest expiry of a rule, the idle timeout and the maximum length of a session,
    - deny and ask rules that hold for each person,
    - the namespaces where Dusty cannot act,
    - the count of pending approval requests for each session (default 10).
16. **The strictest setting applies** across the installation, the federation and the namespace (ADR 385 decision 8). A person can add deny and ask rules, and pick a lower level. A person cannot add an allow rule that the ceiling forbids. A change of the policy narrows live sessions and rules at the next check. Each change writes an audit entry, and the API shows each effective value.

### Audit and "why"

17. **Each agent step** writes the agent block of ADR 380, with the session ID in `agentSession`. The seventh field holds the ID of the one object that allowed the step: the approval, the session approval, the rule or the person's autonomy setting. Open question 4 asks the owner, because ADR 380 names the field `delegationID`.
18. **The "why was this allowed" answer** names: the person's grant, Dusty's ceiling grant, and the approval object of item 17 with its person, time and scope. For a denial it names the never class, the policy rule, the deny rule or `approval-unavailable`.
19. **Each event writes an entry:** a session start and end, each approval request, answer, use and expiry, each rule create, use, expiry and delete, and each policy change. The audit query filters by session and by rule.

### Long and scheduled work

20. **Work in a live session** (a job, a plan, an apply) keeps the session ID and the approval ID. A job that was approved continues after the session ends only for a phase that the person confirmed (ADR 354 decision 2). Other phases stop at their next call.
21. **A standing object** (a run trigger, a drift schedule, a scheduled change) outlives the session. Dusty can propose one. The person approves it with a **standing approval**: an allow rule bound to that one object by stable ID, for the actions that the object starts, with an expiry. The proposed lifetimes are the values of ADR 354 decision 3: 30 days by default and 90 days at most, settings that the API shows. Before the expiry the server notifies the person (RFC 121 decision 15). At the end the object is disabled with the reason `approval-ended`, and the person can approve again or take the object over as their own work (RFC 121 decision 34).
22. **When the person is not there,** an `ask` is a `deny` (item 9). Scheduled work never waits for an answer.

### The modes

23. **The modes `read`, `propose` and `operate` stop being a property of a delegation.** They become the three **action families** that rules, scopes and the ceiling match. `operate` is each action that starts an apply, a destroy, a refresh or another write that RFC 121 held. `propose` keeps ADR 344: a change order that Dusty drafts waits for the person's confirmation.

### Outside agents

24. **An outside client** (the MCP endpoint, a delegated token of RFC 121 decisions 37 to 41) gets the same model: the token family is the session, with the same ends, and each step needs an approval or a rule. Open question 5 asks the owner if this RFC covers outside clients now.

## What this replaces or conflicts with

| Decision | Effect | Owner-tagged |
| --- | --- | --- |
| RFC 121 decisions 9 to 13 (a run names a delegation; the record; the modes; the stored scope) | Replaced by items 3 to 7 and 23 | Adopted by ADR 354 decision 6 (owner) |
| RFC 121 decision 14 (a delegation only with a fresh step) | A session needs no consent page. A rule or a policy change that widens access needs the fresh step of ADR 227. | ADR 354 decision 6 |
| RFC 121 decision 15 (lifetime 30 to 90 days, renewal) | Replaced by items 5, 13 and 21 | ADR 354 decision 6 |
| ADR 354 decision 3 (the lifetimes of a delegation) | Used only for a standing approval (item 21) and, if open question 5 says yes, for an outside client's token family | **Owner (2026-11-07).** Open question 3. |
| RFC 121 decision 16 (the ends) | Kept as the ends of a session (item 5) | ADR 354 decision 6 |
| RFC 121 decision 19 (the installation agent policy) | Recast as the ceiling of items 15 and 16 | ADR 354 decision 6 |
| RFC 121 decision 20 (the never class) | Kept unchanged | ADR 354 decision 6 |
| RFC 121 decision 23 ("There is no 'do not ask again'") | Replaced by the session and always scopes of item 12 | ADR 354 decision 6. **Open question 1.** |
| RFC 121 decisions 31 to 34 (delegated work) | The session or the standing approval takes the place of the delegation (items 20 to 22) | ADR 354 decision 6 |
| RFC 121 decision 51 (the audit block `agent/2`) | Items 17 to 19 | ADR 354 decision 6 |
| ADR 380 decision 1 (the seventh field `delegationID`) | The field holds the approval object | **Owner (2026-11-15).** Open question 4. |
| ADR 385 decision 8 (the strictest setting applies) | The precedent for item 16. No change. | Owner (2026-11-15) |
| ADR 370 (housekeeping principals) | No change. Scheduled work of the server stays with its housekeeping principals. Scheduled work that Dusty proposed runs under the person's standing approval, not under a housekeeping principal. | Owner |

## Open questions

Each question has a recommended answer. One line answers it.

1. **Session and always scopes.** RFC 121 decision 23, adopted by the owner in ADR 354, says "There is no 'do not ask again'". Options: (a) offer once, session and always, with session and always off for `operate` by default; (b) once and session only; (c) once only, as today. Recommendation: (a). It is the harness model that the owner described, and every scope is a stored, listed object.
2. **Lifetimes.** Options: (a) the three plain scopes, and "always" lasts until deleted; (b) "always" takes an expiry from 1 day, 7 days, 30 days or no expiry, default 7 days, the administrator caps it; a session has an idle timeout of 30 minutes and a maximum of 8 hours; (c) as (b) and also "allow for N hours" inside a session. Recommendation: (b). A rule that ends by itself fails safe, and no harness has (c), so it adds a concept with no precedent.
3. **The long lifetimes of ADR 354 decision 3.** Options: (a) keep them only for a standing approval of scheduled work (item 21) and for an outside client's token family; (b) drop them, and a standing approval uses the "always" expiry of question 2. Recommendation: (a). Scheduled work needs a longer, bounded approval, and the values are already the owner's.
4. **The seventh field of the agent block (ADR 380).** Options: (a) keep seven fields and rename `delegationID` to `approvalID`, the ID of the approval, the rule or the autonomy setting that allowed the step; (b) keep `delegationID` empty and add an eighth field. Recommendation: (a). No tag shipped the block, and one field that always names the allowing object answers "why" in one read.
5. **Outside clients.** Options: (a) the same model for outside clients now: the token family is the session; (b) only Dusty now, and outside clients keep the delegation of RFC 121 until a later RFC. Recommendation: (a). Two models for one kind of principal is a hole in the access model that the owner wants to avoid (RFC 121, "The owner's goal").

## ADR check

Read: `docs/adr/INDEX.md`, ADR 354, ADR 370, ADR 380, ADR 385 and RFC 121 decisions 9 to 36 and 51. The conflicts with owner-tagged words are open questions 1, 3 and 4 (ADR 354 decision 6 through RFC 121 decision 23, ADR 354 decision 3, ADR 380 decision 1). Items 1, 14, 16 and 20 keep ADR 354 decisions 2 and 4, ADR 385 decisions 7 and 8 and ADR 344 as written.

## The M10 changes

These changes build on the delegation. None goes to a lane until the owner answers:

| Change | Effect |
| --- | --- |
| `person-delegates-dusty` | Blocked: replaced by the session, the approval and the rule |
| `dusty-run-names-delegation` | Blocked: a run names a session |
| `revoke-stops-work` | Blocked: re-scope to the ends of a session and of a rule |
| `every-step-audited` | Blocked on open question 4 |
| `dusty-proposes-change-order` | Re-scope: the mode `propose` becomes an action family |
| `person-confirms` | Re-scope: the held request becomes the approval request |
| `give-dusty-tools-comment-propose` | Re-scope: its gates read the approval, not the delegation |
| `state-write-gates-context-principal` | Re-scope: as above |

Not affected: `dusty-agent-principal-on-model-connect`, `benchmark-dusty-runs-wait-approval` and `research-default-model-dusty-on`.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). A session, an approval and a person's rule belong to the installation of the person. A namespace policy is written under the fence of its namespace. No check waits for another installation.

## Outcome

Accepted by the owner on 5 December 2026 as [ADR 402](../adr/0402-dusty-acts-on-short-approvals-not-on-long-delegations.md). The owner's words: "all approved as recommended except 2. (b) Also allow "for N hours"."

The answers:

1. Option (a). The scopes are once, session and always. Session and always are off for `operate` by default (ADR 402 decision 1).
2. Option (b), with a change. "Allow always" takes an expiry of 1 day, 7 days, 30 days or no expiry, default 7 days, with an administrator cap. A scope "for N hours" is also allowed. At the owner's request, the PM set its bounds: N is a whole number from 1 to 24 under the same cap, off for `operate` by default, not ended by the end of the session, never renewed, and audited at the grant, each use, the expiry and the revocation (ADR 402 decisions 2 and 3).
3. Option (a). The lifetimes of ADR 354 decision 3 stay only for a standing approval of scheduled work and for the token family of an outside client (ADR 402 decision 4).
4. Option (a). `delegationID` becomes `approvalID` (ADR 402 decision 5).
5. Option (a). Outside clients use the same model now (ADR 402 decision 6).

Items 1 to 24 of the "Proposal" apply, with these answers (ADR 402 decision 7). Item 13 said that no time-boxed approval is offered beyond the expiry of a rule. The scope "for N hours" of answer 2 changes that.
