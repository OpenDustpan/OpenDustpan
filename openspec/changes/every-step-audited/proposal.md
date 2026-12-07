---
version: 13
---

Issue: #4155

Roadmap: `docs/roadmap.md:779` (Every step is audited).

## Why

**Persona: site administrator.** A site administrator reviews what an agent did in an installation. The administrator needs each agent step in the audit log with the agent, the approval that allowed it and the reason, and a hash chain that verifies.

The user path this change must make work:

1. **Console.** Start a Dusty session from the console, answer one approval request with "allow once", then let the agent run the step.
2. **API.** List the entries and read the agent block (with the approval ID) and the reason of each agent step.
3. **API.** Run the chain check and confirm that it verifies.
4. **Docs page.** Follow the audit log guide to repeat the list and check commands.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Read of an entry in a namespace the caller may not read | 404 with the existing error code `audit.entry-not-found`. | `GET /api/audit/entries` |
| Read or chain check during a database gap | 503 with `Retry-After: 5` and the existing error code `namespace.unavailable`, the same answer as every other API gives to a database gap. The code `audit.entry-read-unavailable` means a server that cannot read one entry (501), and a code never changes its meaning. | `GET /api/audit/check` |
| An agent call with an invalid reason | 400 with the existing error code `audit.reason-invalid`. The answer repeats nothing of the input. One denial entry is written with the fixed reason text "reason not valid" and no part of the input. The `Toolset` of `dusty-run-names-delegation` gives this answer. | `GET /api/audit/entries` |
| The server cannot write the audit entry of an agent step or of a denial | 503 with the NEW error code `audit.entry-write-unavailable`. The call has no effect. The `Toolset` of `dusty-run-names-delegation` gives this answer from the error of the adapter of this change. When the cause is a database gap, the answer is the existing 503 `namespace.unavailable` with `Retry-After: 5` (task 2.10). | Try again later |

Evidence for the claims above:

- The audit log port exists on main. Proof: `pkg/audit/audit.go`.
- The entries route and the check route exist. Proof: `internal/api/audit/routes.go:49` (entries) and `:51` (check).
- Two error codes exist. Proof: `internal/errcode/catalog_audit.go:8` (`audit.entry-not-found`) and `:17` (`audit.reason-invalid`). The earlier draft of this change called `audit.reason-invalid` NEW. It is not.
- A database gap already has one answer for every API: `problem.Writer.Problem` (`internal/api/problem/problem.go:317`) answers `namespace.ErrUnavailable` with `StoreUnavailable()` (503, `namespace.unavailable`, `Retry-After` from `StoreRetryAfter`, 5 seconds, `:370`) before it calls the class of a domain. The comment there says that no class of a domain may turn it into another answer. So the audit map `requestErrors` (`internal/api/audit/audit.go:562`) cannot answer a NEW code `audit.unavailable`, and this change adds no such code (decision 10 of `design.md`). The code `audit.entry-read-unavailable` exists (`internal/errcode/catalog_audit.go:11`), but it means a store that cannot read one entry, and `internal/api/audit/audit.go:580` answers it with 501. The catalog says that a code never changes its meaning (`internal/errcode/catalog_audit.go:3`).
- The entry has a `Reason` field and a check for it. Proof: `pkg/audit/audit.go:153` (`MaxReasonLen` is 500), `:182` (`ErrInvalidReason`) and `:195` (`ValidateReason`).
- The agent block exists on main with six of its seven fields. Proof: `pkg/audit/audit.go:256` (`NewOrigin`). The seventh field is `DelegationID` in the code on main. ADR 402 decision 5 renames it to `approvalID`. It depends on an approval object that main does not have (`rg -n 'DelegationID' -g '*.go' .` finds no production use).
- Main has no production `Toolset`. `agent.Toolset` is an interface (`internal/agent/toolset.go:18`). Its only implementation is the fake in (read only) `internal/agent/agenttest/toolset_fake_test.go`. No code outside a test calls `RecordToolCall`: `rg -n 'RecordToolCall' -g '*.go' -g '!*_test.go' .` prints only `internal/agent/toolset.go:133` and `:135` (the port itself). So this change tests the adapter of the port directly, and the `Toolset` assertions are in `dusty-run-names-delegation`.
- The audit store writes one entry for each call: `Store.Append` (`pkg/audit/audit.go:780`) and `ServerStore.AppendServer` (`pkg/audit/audit.go:815`). No port writes two entries in one transaction: `rg -n '^\s+Append[A-Za-z]*\(' pkg/audit -g '!*_test.go'` prints only `pkg/audit/audit.go:780` (`Append`), `:815` (`AppendServer`) and `:839` (`AppendIfNewestDiffers`), and each writes one entry. The NEW port `audit.MultiAppender` fills the gap for the tool entry and the reveal entry.
- The audit export is covered by e2e and the guide exists. Proof: `e2e/audit_export_test.go` and `docs/guides/audit-log.md`.

## What Changes

- The NEW server adapter of the `ToolAuditor` port (`internal/agent/toolset.go:132`) writes one audit entry for each record of an allowed tool call. The entry carries the agent block of ADR 380 with `approvalID` set, and the existing `Reason` field of the entry (ADR 380 decision 1: the agent block holds seven fields, and the reason of an agent step stays the existing field of the entry).
- For each record of a refused tool call, the adapter writes one denial entry that names the approval where it is known and the cause. A well-formed approval ID that names no approval is stored, and the entry says "unknown approval". A malformed value is not stored, and the entry says "malformed approval ID" (ADR 406, D3-3).
- The reason comes from the call and `audit.ValidateReason` checks it as it is on main (ADR 406, D3-1). The `Toolset` checks it first, in `dusty-run-names-delegation`. A refusal writes a denial entry with the fixed reason text "reason not valid" and no part of the invalid value. The adapter checks the reason again (defense in depth), and `audit.Entry.Validate` is the third layer.
- An allowed record with a malformed approval ID is an error, and the adapter writes no entry.
- For a record with `RevealCount` above 0, the adapter writes the tool entry and the reveal entry in one transaction, or neither, through the NEW port `audit.MultiAppender`. A failed write is an error, never nil.
- `RecordToolCall` returns the NEW `StepID` of the first entry, and the NEW method `RecordToolOutcome` writes the outcome entry of an allowed step after its effect, linked to the first entry (decision 1 of `design.md`). A denial entry holds the cause in the existing field `Entry.Reason`, with `Entry.Outcome` `denied`, and a valid reason of the call in the change `callReason` (decision 7 of `design.md`). An outcome binds only to its own step, and a step has at most one outcome (decision 8 of `design.md`).
- The key `stepEntry` is reserved: only the outcome path of the store writes it. A unique index on the NEW column `step_entry` refuses a second outcome (decision 9 of `design.md`).
- A restore derives the column `step_entry` again from the hashed `stepEntry` change of each staged audit entry. It refuses a backup whose column and change do not match, and writes nothing (decision 9 of `design.md`, task 2.8b).
- `NewOrigin` accepts a block with only `approvalID` set. Its test changes (ADR 406, D3-2).
- When the store cannot write the entry of a record, the adapter returns an error and leaves no entry. The `Toolset` of `dusty-run-names-delegation` then gives the call no effect and answers 503 with the NEW error code `audit.entry-write-unavailable` (ADR 406, D2-6). This change owns the code and adds it to the catalog (task 2.7). `dusty-proposes-change-order` and `dusty-run-names-delegation` use it and do not add it.
- Audit reads return the block and the reason. The chain check covers them. The hash input has no version and no path for old entries (ADR 380 decision 3).
- The seventh field of the block is renamed from `delegationID` to `approvalID` in the code, the store column (`approval_id`), the backup table list and the API answer (ADR 402 decision 5 and its Consequences). It holds the ID of the approval, the session approval, the approval rule or the autonomy setting that allowed the step. No migration and no alias.
- An entry of an action with no namespace goes to the installation scope chain, as an entry of a person does on main.

Out of scope:

- The seven-field block itself. `audit-entry-has-no-agent` owns the type and the hash input of the other six fields.
- The Dusty session, the approval request, the scopes and the approval rules, and their own audit entries (grant, use, expiry, revocation). They are in `person-delegates-dusty`.
- The refusal of agent work after the end of a session or an approval. It is in `revoke-stops-work`.
- Change order drafting and confirmation.
- Model connect and the Dusty run loop.
- The production `Toolset` and its assertions: the reason check before any check or effect, the refusal with 400 `audit.reason-invalid`, no effect when the record fails, and the map of `ErrAuditFailed` to 503 `audit.entry-write-unavailable`. They are in `dusty-run-names-delegation` (its tasks 1.7 to 1.11, next to its tasks 2.3 and 2.8).

Depends on:

- `person-delegates-dusty` (the approval object and its ID). After ADR 402 it must be re-written as the session and approval change. Its new form does not exist yet.
- `audit-entry-has-no-agent` (still an active change; it makes the agent block).
- The Dusty run job (`dusty-run-names-delegation`) is not a dependency. That change depends on this one (the field `ApprovalID`, the NEW fields of `ToolCallRecord` and the adapter of the `ToolAuditor` port). This change must not depend on it back. This change tests the adapter directly. `dusty-run-names-delegation` fills the record at each tool call (its task 2.8), holds the `Toolset` tests that moved from this change (its tasks 1.7 to 1.11) and adds the e2e step of an agent step (its task 3.5). Step 1 of the user path above works through the console only after that change.
- `audit-agent-block` is archived and landed. It is no longer a dependency.

## Usability

Where the path still costs the person time or surprises them:

- The reader sees the approval and the reason in one entry with no second lookup.
- A chain failure names the first bad sequence number and the one check command.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Context writes are audited on main. (`pkg/dustpan/context_test.go:748 (TestContextWritesAreAudited)`)
- Audit chain families are tested on main. (`pkg/access/audit_chain_families_test.go:11 (TestAuditChainFamilies)`)
- User-agent truncation for audit entries is tested on main. (`pkg/audit/user_agent_test.go:14 (TestTruncateUserAgentKeepsRunes)`)
- The audit kind `audit-read` is defined on main. (`pkg/audit/audit.go:69 (audit-read)`)
- The error code `audit.entry-not-found` is defined on main. (`internal/errcode/catalog_audit.go:8 (audit.entry-not-found)`)
- The chain hash covers `DelegationID` and `Reason` on main. Task 2.5 renames the field. (`pkg/audit/audit.go:661 (hashWithChanges)`; tests `pkg/audit/agent_block_test.go:52 (TestComputeHashAgentBlock)` and `:139 (TestComputeHashDiffersForEachAgentField)`)
- `NewOrigin` refuses a block that has only `approvalID` set, unless `breakGlass` is set. (`pkg/audit/audit.go:256 (NewOrigin)`; test row "delegation without identity" of `pkg/audit/agent_block_test.go:383 (TestNewOriginRefusesPartialOrigin)`) ADR 406 changes this: task 2.6.
- `audit.ValidateReason` accepts valid UTF-8 of at most 500 characters with no hidden character. (`pkg/audit/audit.go:195 (ValidateReason)`)
- No 503 error code for a failed audit write exists on main. The Audit API table of `docs/reference/tool-neutral-error-codes.md` lists `audit.entry-not-found`, `audit.entry-read-unavailable` and `audit.export-not-recorded`.

## ADR check

Each quote is copied from the file in `docs/adr/`. The owner tags, the "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`.

**ADR 380: The delegation in the agent block of an audit entry** (owner-tagged).

- Decisions that apply: 1 (changed by ADR 402), 2 (extended by ADR 406) and 3 (current). Changed by: ADR 402 changes decision 1; ADR 406 extends decision 2. Chain to the end: ADR 402, 406, 409 (ADR 409 extends ADR 406 decision 11 only, which this change does not use). Current rule: this ADR, with ADR 402, 406. It changes ADR 126 decision 10.
- Quote, decision 1: "The agent block of ADR 126 decision 10 holds seven fields in this fixed order: `agentRun`, `agentSession`, `tool`, `argsDigest`, `breakGlass` as `true` or `false`, `secretStage`, and `delegationID`."
- Quote, decision 1: "`delegationID` is the stable ID of the delegation of ADR 354 under which the agent acted (ADR 362), and it is empty when the step had no delegation."
- Quote, decision 3: "The block keeps the text `agent/1`."
- Effect: the seventh field of the block keeps its place. ADR 402 renames it. There is no block version and no compatibility path.
- Conflict: none.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 5 (current). Changed by: ADR 406 extends decision 7, which this change does not use. Chain to the end: ADR 406, 409. Current rule: this ADR, with ADR 406. It changes ADR 380 decision 1.
- Quote, decision 5: "The seventh field is `approvalID`. It holds the stable ID of the object that allowed the step (ADR 362). That object is an approval, a session approval, an approval rule or the autonomy setting. It is empty when the step had no such object. The block keeps the text `agent/1`."
- Quote, Consequences: "Before the first tag, the code changes three names."
- Quote, decision 3: "Each action under it carries that approval ID."
- Effect: the seventh field is `approvalID`. Task 2.5 renames the code field, the column and the backup field. An action under a "for N hours" approval carries that approval ID like any other approval.
- Conflict: none.

**ADR 406: Dusty: the ends of a session, change order drafts and the audit of agent steps** (owner-tagged (all decisions), 2026-12-05). On main: `docs/adr/0406-dusty-session-ends-change-order-drafts-and-the-audit-of-agent-steps.md`.

- Decisions that apply: 13 (D2-6), 14 (D3-1), 15 (D3-2), 16 (D3-3), all current. Changed by: ADR 409 extends decision 11, which this change does not use. Chain to the end: ADR 409. Current rule: this ADR, with ADR 409. It extends ADR 380 decision 2.
- Quote, decision 14 (D3-1): "The reason of an agent step comes from the call. `audit.ValidateReason` accepts or refuses it as it is, with no other allowlist."
- Quote, decision 15 (D3-2): "`audit.NewOrigin` accepts an agent block with only `approvalID` set. Its test changes."
- Quote, decision 16 (D3-3): "Unknown (which we can store) is different from malformed (which does not flush the ID)." and "A value that has the format of an approval ID, but names no approval, is stored in the denial entry. The entry says "unknown approval"." and "A value that does not have that format is not stored in the entry, also not in part. The entry says "malformed approval ID"." and "Each case has its own test. Each test sends its input directly to each layer, as if every other layer failed."
- Quote, decision 13 (D2-6): "A denial entry that the server cannot write answers 503 with a new error code for a failed audit write. The call fails closed: the server does not do the step."
- Effect: the reason comes from the call and is checked as it is, at three layers (the `Toolset` of `dusty-run-names-delegation`, the adapter, `audit.Entry.Validate`). `NewOrigin` accepts `approvalID` alone. The adapter checks the ID format at its own layer. A failed write is an error, and the `Toolset` answers 503 `audit.entry-write-unavailable` (NEW).
- Record before effect: decision 1 of `design.md` follows ADR 406 decision 13 (D2-6), line 84: "A denial entry that the server cannot write answers 503 with a new error code for a failed audit write. The call fails closed: the server does not do the step." The entry of an allowed step is written before the effect, and a failed write stops the step. The outcome entry after the effect links to that first entry. A failed outcome write leaves the effect and the first entry, and writes one log line with the step ID. When the effect is a write to the same store, one transaction for both is allowed but not required.
- Conflict: none. ADR 406 changes the test of `NewOrigin`, which ADR 380 decision 2 allows.

**ADR 126: The audit entry of an agent step** (not owner-tagged).

- Decision that applies: 10 (changed by ADR 380). Changed by: ADR 129, 380. Chain to the end: ADR 129, 380. Current rule: this ADR, with ADR 129, 380.
- Effect: the block is the one that ADR 380 gives.
- Conflict: none.

**ADR 120: Dusty, the built-in agent, runs on durable operations** (not owner-tagged).

- Decision that applies: 5 (current). Changed by: ADR 128, 129, 210, 297, 311, 314, 354, 367. Chain to the end: ADR 128, 129, 210, 297, 311, 314, 354, 367, 190, 222, 227, 286, 247, 301, 333, 357, 225, 299, 300, 344, 365, 335, 351, 320, 339, 373, 385, 372, 328, 359, 368, 377, 332, 376. Current rule: this ADR, with ADR 128, 129, 210, 297, 311, 314, 354, 367.
- Quote: "The audit log must be on. Every tool call writes an audit entry (ADR 126)."
- Effect: a tool call whose entry cannot be written is refused. ADR 406 gives the answer: 503 `audit.entry-write-unavailable` (NEW).
- Conflict: none.

**ADR 354: Agent principals, delegation and the kind agent** (owner-tagged). RFC 121 decision 51 lists the entries of a delegation: "Each delegation create, renew, use, revoke, expiry and end ... writes an entry."

- Changed by: ADR 402 changes decisions 3 and 6. RFC 139 item 19 recasts decision 51: each session start and end, each approval request, answer, use and expiry, and each rule create, use, expiry and delete writes an entry. Current rule: this ADR, with ADR 402. Conflict: none.

**ADR 298: PostgreSQL failover readiness** (not owner-tagged). Decision 2 is current; changed by ADR 337 (decision 9).

- Quote: "Requests fail fast with 503."
- Effect: a read or a check that needs the database during a gap answers 503. Conflict: none.

## Open questions

Open questions: none

Questions considered and answered:

- How does an agent call give its reason, and what may the reason hold? The reason comes from the call, and `audit.ValidateReason` checks it as it is (ADR 406, D3-1). No ASCII allowlist.
- How does an entry get a block with only `approvalID`? `NewOrigin` accepts it, and its test changes (ADR 406, D3-2).
- What does the denial entry hold for an ID that names no approval? A well-formed ID is stored, with the text "unknown approval". A malformed value is not stored, and the entry says "malformed approval ID" (ADR 406, D3-3).
- What does the caller get when a denial entry cannot be written? 503 with the NEW code `audit.entry-write-unavailable`, and the call fails closed (ADR 406, D2-6).
- Where are the `Toolset` assertions (no effect when the record fails, the map to 503, the reason check before any check)? Main has no production `Toolset`, so this change cannot test them. They are tasks 1.7 to 1.11 of `dusty-run-names-delegation`, which edits `internal/agent/toolset.go` (its tasks 2.3 and 2.8) and depends on this change. This change tests the adapter directly.
- Does a refused reason write an entry? Yes. One denial entry with the fixed reason "reason not valid" and no part of the invalid value. The entry shows that the call came, and holds nothing that `audit.ValidateReason` refused.
- Are the tool entry and the reveal entry written apart? No. One transaction through the NEW port `audit.MultiAppender`, or neither entry.

- Does an agent step run when the audit log is off? No. ADR 120 decision 5.
- What if the append of a step fails? The step is refused with no effect (ADR 120 decision 5, with RFC 121 decision 51).
- How do old entries verify after the hash input changes? The earlier answer (hash-input versions 1 and 2) is withdrawn. ADR 380 decision 3 gives no block version and no compatibility path, because no tag shipped (rule: no shim for a shape that no tag shipped).
