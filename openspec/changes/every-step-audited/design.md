## Context

An agent step uses the same REST API as a person. The audit log stores one hash chain for each namespace and one for the installation. `audit-entry-has-no-agent` makes the agent block of ADR 380. This change writes the approval ID into its seventh field and keeps the reason in the existing `Reason` field of `audit.Entry`. The chain covers both without a version.

The entry of a tool call goes through the `ToolAuditor` port of `internal/agent` (`RecordToolCall`). This change adds the approval ID and the reason to `ToolCallRecord` and the server adapter of the port. The Dusty run job (`dusty-run-names-delegation`) depends on this change. It fills the two fields at each tool call. This change does not wait for it.

ADR 406 (owner, 2026-12-05) settles the reason, the block with only `approvalID`, the denial entry of an unknown or a malformed approval ID, and the answer to a failed audit write.

## Decisions

1. **The approval in the block, the reason in `Entry.Reason`** (ADR 380 decision 1). `audit.Entry` gets no new field. An allowed step writes its entry in the same transaction as the step. A denied step writes a denial entry in its own transaction.
2. **No version, no old path** (ADR 380 decision 3). The block keeps the text `agent/1`. The change writes no code to verify an entry of an older shape.
3. **A refused reason writes no entry.** The reason comes from the call. `audit.ValidateReason` checks it as it is on main and refuses it with `audit.reason-invalid`. The answer repeats nothing of the input (ADR 406, D3-1).
4. **`approvalID` alone is a valid block** (ADR 406, D3-2). `NewOrigin` accepts a block with only `approvalID` set. The session and approval lifecycle entries use it. Each field still passes `checkOriginFields`.
5. **Unknown is not malformed** (ADR 406, D3-3). The service checks the approval ID against the ID format first. A value that fails the check is not stored, and the denial entry says "malformed approval ID". A well-formed value that names no approval is stored in `approvalID`, and the denial entry says "unknown approval".
6. **Fail closed on the audit write** (ADR 406, D2-6). When the entry of an allowed step or a denial entry cannot be written, the call has no effect, and the server answers 503 with the NEW code `audit.entry-write-unavailable`.

## Structure

The agent entry is built only by the constructor of the block. A agent entry with no approval ID cannot be built.

## Risks

- Transcript text stays out of the entry. It holds the reason and references only.
- A forged approval ID may fill the log. Only a well-formed ID is stored, so the stored text is bounded by the ID format. A malformed value never reaches the log.
- A block with only `approvalID` could hide a partial agent call. The other partial blocks stay refused.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service (NEW `pkg/dustpan/agent_audit_test.go`) | The service refuses an agent call that no approval allows, a call after its approval or its session ended, and an invalid reason. It writes a denial entry for each refusal except `audit.reason-invalid`. | Send a call with an empty, a forged, a revoked and a replayed approval ID directly to the service. Each is refused. An invalid reason writes no entry. |
| service, approval ID format | The service checks the approval ID against the ID format before it stores it. | Send a malformed value (a control character, a value over the length limit, text that is not valid UTF-8). The denial entry says "malformed approval ID" and holds no part of the value. Send a well-formed ID that names nothing. The entry says "unknown approval" and stores the ID. |
| service, audit write | The step or the denial and its entry fail together. | Fail the audit write of an allowed step and of a denial. Each answers 503 `audit.entry-write-unavailable`, and the step has no effect. |
| port adapter, `NewOrigin` | `NewOrigin` accepts `approvalID` alone and refuses every other partial block. | Build a block with only `approvalID`: accepted. Build a block with only the tool, the digest or the stage: refused. Build a block with only a hostile `approvalID`: refused by `checkOriginFields`. |
| port adapter (`pkg/audit/agent_block_test.go`: `TestNewOriginRefusesHostileFields` at :228 and :336; `pkg/audit/audittest/chain.go` for the sqlite and postgres stores) | The adapter binds the entry to the resolved approval, hashes the block and the reason, and takes the sequence number from the database in the same transaction. | Write two entries with the same body and different approval IDs and check that the hashes differ. Append from two instances at the same time and check for no gap and no duplicate. Strip `approvalID` from a stored entry and check that the chain check fails. |
| HTTP handler (`internal/api/audit/audit_test.go`) | The handler requires authentication, returns only the scopes that the caller may read, and answers 503 with `Retry-After: 5` during a database gap. | Read the entries of another namespace with a namespace token and check `audit.entry-not-found`. Tamper one agent entry and check that `GET /api/audit/check` names its sequence number. Block the database and check for 503. |
