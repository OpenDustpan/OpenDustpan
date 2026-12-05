---
version: 3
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
| Read or chain check during a database gap | 503 with `Retry-After: 5` and the NEW error code `audit.unavailable`. The code `audit.entry-read-unavailable` means a server that cannot read one entry (501), and a code never changes its meaning. | `GET /api/audit/check` |
| A agent call with an invalid reason | 400 with the existing error code `audit.reason-invalid`. The answer repeats nothing of the input. | `GET /api/audit/entries` |
| The server cannot write the audit entry of an agent step or of a denial | 503 with the NEW error code `audit.entry-write-unavailable`. The call has no effect. | Try again later |

Evidence for the claims above:

- The audit log port exists on main. Proof: `pkg/audit/audit.go`.
- The entries route and the check route exist. Proof: `internal/api/audit/routes.go:49` (entries) and `:51` (check).
- Two error codes exist. Proof: `internal/errcode/catalog_audit.go:8` (`audit.entry-not-found`) and `:17` (`audit.reason-invalid`). The earlier draft of this change called `audit.reason-invalid` NEW. It is not.
- `audit.unavailable` is NEW. The code `audit.entry-read-unavailable` exists (`internal/errcode/catalog_audit.go:11`), but it means a store that cannot read one entry, and `internal/api/audit/audit.go:580` answers it with 501. The catalog says that a code never changes its meaning (`internal/errcode/catalog_audit.go:3`). Other domains use the same form for a store gap, for example `namespace.unavailable` (`internal/errcode/catalog_namespace.go:15`).
- The entry has a `Reason` field and a check for it. Proof: `pkg/audit/audit.go:153` (`MaxReasonLen` is 500), `:182` (`ErrInvalidReason`) and `:195` (`ValidateReason`).
- The agent block exists on main with six of its seven fields. Proof: `pkg/audit/audit.go:256` (`NewOrigin`). The seventh field is `DelegationID` in the code on main. ADR 402 decision 5 renames it to `approvalID`. It depends on an approval object that main does not have (`rg -n 'DelegationID' -g '*.go' .` finds no production use).
- The audit export is covered by e2e and the guide exists. Proof: `e2e/audit_export_test.go` and `docs/guides/audit-log.md`.

## What Changes

- Each step that an agent takes under an approval writes one audit entry. The entry carries the agent block of ADR 380 with `approvalID` set, and the existing `Reason` field of the entry (ADR 380 decision 1: the agent block holds seven fields, and the reason of an agent step stays the existing field of the entry).
- Each refused agent call writes one denial entry that names the approval where it is known and the cause. A well-formed approval ID that names no approval is stored, and the entry says "unknown approval". A malformed value is not stored, and the entry says "malformed approval ID" (ADR 406, D3-3).
- The reason comes from the call and `audit.ValidateReason` checks it as it is on main (ADR 406, D3-1).
- `NewOrigin` accepts a block with only `approvalID` set. Its test changes (ADR 406, D3-2).
- When the server cannot write the entry of an agent step or a denial entry, the call has no effect. The server answers 503 with the NEW error code `audit.entry-write-unavailable` (ADR 406, D2-6).
- Audit reads return the block and the reason. The chain check covers them. The hash input has no version and no path for old entries (ADR 380 decision 3).
- The seventh field of the block is renamed from `delegationID` to `approvalID` in the code, the store column (`approval_id`), the backup table list and the API answer (ADR 402 decision 5 and its Consequences). It holds the ID of the approval, the session approval, the approval rule or the autonomy setting that allowed the step. No migration and no alias.
- An entry of an action with no namespace goes to the installation scope chain, as an entry of a person does on main.

Out of scope:

- The seven-field block itself. `audit-entry-has-no-agent` owns the type and the hash input of the other six fields.
- The Dusty session, the approval request, the scopes and the approval rules, and their own audit entries (grant, use, expiry, revocation). They are in `person-delegates-dusty`.
- The refusal of agent work after the end of a session or an approval. It is in `revoke-stops-work`.
- Change order drafting and confirmation.
- Model connect and the Dusty run loop.

Depends on:

- `person-delegates-dusty` (the approval object and its ID). After ADR 402 it must be re-written as the session and approval change. Its new form does not exist yet.
- `audit-entry-has-no-agent` (still an active change; it makes the agent block).
- The Dusty run job (`dusty-run-names-delegation`) is not a dependency. That change depends on this one for the field `ApprovalID`, so this change must not wait for it. This change writes the entry through the `ToolAuditor` port on main (`internal/agent/toolset.go:132`). `dusty-run-names-delegation` fills the approval ID and the reason at each tool call (its task 2.8) and adds the e2e step of an agent step (its task 3.5). Step 1 of the user path above works through the console only after that change.
- `audit-agent-block` is archived and landed. It is no longer a dependency.

## Usability

Where the path still costs the person time or surprises them:

- The reader sees the approval and the reason in one entry with no second lookup.
- A chain failure names the first bad sequence number and the one check command.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Context writes are audited on main. (`pkg/dustpan/context_test.go:747 (TestContextWritesAreAudited)`)
- Audit chain families are tested on main. (`pkg/access/audit_chain_families_test.go:11 (TestAuditChainFamilies)`)
- User-agent truncation for audit entries is tested on main. (`pkg/audit/user_agent_test.go:14 (TestTruncateUserAgentKeepsRunes)`)
- The audit kind `audit-read` is defined on main. (`pkg/audit/audit.go:69 (audit-read)`)
- The error code `audit.entry-not-found` is defined on main. (`internal/errcode/catalog_audit.go:8 (audit.entry-not-found)`)
- The chain hash covers `DelegationID` and `Reason` on main. Task 2.5 renames the field. (`pkg/audit/audit.go:640 (hashWithChanges)`; tests `pkg/audit/agent_block_test.go:52 (TestComputeHashAgentBlock)` and `:139 (TestComputeHashDiffersForEachAgentField)`)
- `NewOrigin` refuses a block that has only `approvalID` set, unless `breakGlass` is set. (`pkg/audit/audit.go:256 (NewOrigin)`; test row "delegation without identity" of `pkg/audit/agent_block_test.go:383 (TestNewOriginRefusesPartialOrigin)`) ADR 406 changes this: task 2.6.
- `audit.ValidateReason` accepts valid UTF-8 of at most 500 characters with no hidden character. (`pkg/audit/audit.go:195 (ValidateReason)`)
- No 503 error code for a failed audit write exists on main. The Audit API table of `docs/reference/tool-neutral-error-codes.md` lists `audit.entry-not-found`, `audit.entry-read-unavailable` and `audit.export-not-recorded`.

## ADR check

Each quote is copied from the file in `docs/adr/`. The owner tags, the "Changed by" chain and the "Current rule" come from `docs/adr/INDEX.md`.

**ADR 380: The delegation in the agent block of an audit entry** (owner-tagged).

- Decisions that apply: 1 (changed by ADR 402), 2 and 3 (current). Changed by: ADR 402 changes decision 1. Chain to the end: ADR 402. Current rule: this ADR, with ADR 402. It changes ADR 126 decision 10.
- Quote, decision 1: "The agent block of ADR 126 decision 10 holds seven fields in this fixed order: `agentRun`, `agentSession`, `tool`, `argsDigest`, `breakGlass` as `true` or `false`, `secretStage`, and `delegationID`."
- Quote, decision 1: "`delegationID` is the stable ID of the delegation of ADR 354 under which the agent acted (ADR 362), and it is empty when the step had no delegation."
- Quote, decision 3: "The block keeps the text `agent/1`."
- Effect: the seventh field of the block keeps its place. ADR 402 renames it. There is no block version and no compatibility path.
- Conflict: none.

**ADR 402: Dusty acts on short approvals, not on long delegations** (owner-tagged (all decisions)).

- Decisions that apply: 3 (current), 5 (current). Changed by: -. Chain to the end: none. Current rule: this ADR. It changes ADR 380 decision 1.
- Quote, decision 5: "The seventh field is `approvalID`. It holds the stable ID of the object that allowed the step (ADR 362). That object is an approval, a session approval, an approval rule or the autonomy setting. It is empty when the step had no such object. The block keeps the text `agent/1`."
- Quote, Consequences: "Before the first tag, the code changes three names."
- Quote, decision 3: "Each action under it carries that approval ID."
- Effect: the seventh field is `approvalID`. Task 2.5 renames the code field, the column and the backup field. An action under a "for N hours" approval carries that approval ID like any other approval.
- Conflict: none.

**ADR 406: Dusty ends, change-order drafts and agent audit** (owner, 2026-12-05). Another pull request writes this ADR now. It is not on main yet, so this check gives the decisions in short form and quotes no line.

- D3-1: the reason of an agent call comes from the call and is checked by `audit.ValidateReason` as it is on main. No ASCII allowlist is added.
- D3-2: `NewOrigin` accepts a block with only `approvalID` set, and its test changes (ADR 380 decision 2).
- D3-3: an approval ID that passes the ID format check but names no approval is stored in the denial entry, and the entry says "unknown approval". A malformed value is not stored, and the entry says "malformed approval ID". Each case has its own test.
- D2-6: a failed audit write gets a NEW 503 code and fails closed. The code is `audit.entry-write-unavailable`.
- Effect: the four open questions of this change are answered.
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

- Does an agent step run when the audit log is off? No. ADR 120 decision 5.
- What if the append of a step fails? The step is refused with no effect (ADR 120 decision 5, with RFC 121 decision 51).
- How do old entries verify after the hash input changes? The earlier answer (hash-input versions 1 and 2) is withdrawn. ADR 380 decision 3 gives no block version and no compatibility path, because no tag shipped (rule: no shim for a shape that no tag shipped).
