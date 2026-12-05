## Context

An agent step uses the same REST API as a person. The audit log stores one hash chain for each namespace and one for the installation. `audit-entry-has-no-agent` makes the agent block of ADR 380. This change writes the approval ID into its seventh field and keeps the reason in the existing `Reason` field of `audit.Entry`. The chain covers both without a version.

The entry of a tool call goes through the `ToolAuditor` port of `internal/agent` (`RecordToolCall`). Main has no production `Toolset`: `agent.Toolset` is an interface (`internal/agent/toolset.go:18`), its only implementation is the fake in `internal/agent/agenttest/toolset_fake_test.go`, and no code outside a test calls `RecordToolCall`. So this change owns the port side only: the NEW fields of `ToolCallRecord`, the NEW server adapter of the port, and the NEW port of the audit store that writes two entries in one transaction. The tests of this change call the adapter directly.

The `Toolset` side moves to `dusty-run-names-delegation`, next to its tasks 2.3 and 2.8, which edit `internal/agent/toolset.go`: the reason check before any other check, the refusal with 400 `audit.reason-invalid`, no effect when the record fails, and the map of `ErrAuditFailed` to 503 `audit.entry-write-unavailable`. `dusty-run-names-delegation` depends on this change. This change does not depend on it.

ADR 406 (owner, 2026-12-05) settles the reason, the block with only `approvalID`, the denial entry of an unknown or a malformed approval ID, and the answer to a failed audit write.

## Decisions

1. **The approval in the block, the reason in `Entry.Reason`** (ADR 380 decision 1). `audit.Entry` gets no new field. One `RecordToolCall` is one transaction of the audit store: it writes all the entries of the record, or none. An allowed step writes its entry in the same transaction as the step. The change that lands the production `Toolset` (`dusty-run-names-delegation`) owns how the effect of the step and the audit write share one transaction. A denied step writes a denial entry in its own transaction.
2. **No version, no old path** (ADR 380 decision 3). The block keeps the text `agent/1`. The change writes no code to verify an entry of an older shape.
3. **A refused reason writes a denial entry with a fixed text.** The reason comes from the call. `audit.ValidateReason` checks it as it is on main (ADR 406, D3-1). The `Toolset` checks it first, before any other check and before any effect, and refuses it with 400 `audit.reason-invalid` (`dusty-run-names-delegation`). The refusal writes one denial entry whose reason is the fixed text "reason not valid". The entry holds no part of the invalid value, and the answer repeats nothing of the input. The adapter calls `audit.ValidateReason` again as a defense-in-depth layer. `audit.Entry.Validate` in the store is the third layer.
4. **`approvalID` alone is a valid block** (ADR 406, D3-2). `NewOrigin` accepts a block with only `approvalID` set. The session and approval lifecycle entries use it. Each field still passes `checkOriginFields`.
5. **Unknown is not malformed** (ADR 406, D3-3). The adapter checks the approval ID against the ID format before the store. On a denied record, a value that fails the check is not stored, and the denial entry says "malformed approval ID". A well-formed value that names no approval is stored in `approvalID`, and the denial entry says "unknown approval". On an allowed record, a value that fails the check is an error, and the adapter writes no entry: an allowed step always has a well-formed approval ID.
6. **A failed audit write is an error** (ADR 406, D2-6). When the store cannot write an entry of the record, the adapter returns an error, never nil, and leaves no entry. The `Toolset` then fails the call with `ErrAuditFailed` (`internal/agent/toolset.go:133`), and the API answers 503 with the NEW code `audit.entry-write-unavailable`. The `Toolset` part is in `dusty-run-names-delegation`.
7. **The tool entry and the reveal entry are one write.** For a record with `RevealCount` above 0, the adapter writes the tool entry and the reveal entry through the NEW port `audit.MultiAppender` in one transaction, or neither. A reveal with no tool entry, or a tool entry with no reveal entry, cannot be stored.

## Structure

The agent entry is built only by the constructor of the block. A agent entry with no approval ID cannot be built.

The adapter is an unexported type in `pkg/dustpan/agent_audit.go` with a constructor that refuses a nil store. Its one path to the store is `MultiAppender`, so the tool entry and the reveal entry cannot be written apart. A record with a malformed approval ID cannot reach the store, because the adapter builds the entry only from a value that passed the format check.

## Contract

- `internal/agent`, `ToolCallRecord` (`internal/agent/toolset.go:102`): NEW fields `ApprovalID string` (the stable ID of the object that allowed the call, or the value that the call carried for a denial) and `Reason string` (the reason of the call, or the fixed text "reason not valid" for that refusal), and NEW field `Cause string` (the fixed text of the cause of a denial, for example "unknown approval"; empty for an allowed call).
- `pkg/audit`, NEW port:

  ```go
  type MultiAppender interface {
      AppendAll(ctx context.Context, fence namespace.Fence, entries []Entry) ([]Entry, error)
      AppendServerAll(ctx context.Context, entries []Entry) ([]Entry, error)
  }
  ```

  Each method writes all of `entries` in one transaction, with consecutive sequence numbers in one scope, or writes none. Errors: `ErrInvalidEntry` when an entry fails validation or names another scope, `namespace.ErrNotFound` and `namespace.ErrFenced` as `Store.Append` returns them (`pkg/audit/audit.go:780`). The SQLite and PostgreSQL stores implement it and run its conformance cases in `pkg/audit/audittest`.
- `pkg/dustpan`, NEW `NewToolAuditor(store audit.MultiAppender, ...) (agent.ToolAuditor, error)`. `RecordToolCall` returns an error that wraps `audit.ErrInvalidReason` for an invalid reason, `audit.ErrInvalidOrigin` for an allowed record with a malformed approval ID, and the store error for a failed write. It never returns nil when no entry was written.

## Risks

- Transcript text stays out of the entry. It holds the reason and references only.
- A forged approval ID may fill the log. Only a well-formed ID is stored, so the stored text is bounded by the ID format. A malformed value never reaches the log.
- A block with only `approvalID` could hide a partial agent call. The other partial blocks stay refused.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| `Toolset` and loop (in `dusty-run-names-delegation`) | The reason check before any check or effect, the approval match, no effect when the record fails, and the map of `ErrAuditFailed` to 503. | In `dusty-run-names-delegation` tasks 1.7 to 1.11. |
| port adapter, reason (NEW `pkg/dustpan/agent_audit_test.go`) | The adapter calls `audit.ValidateReason` again. | Send records directly to the adapter with a reason that holds a CR, an LF, U+2028, a bidirectional override (U+202E), 501 code points, and bytes that are not valid UTF-8. Each returns an error that wraps `audit.ErrInvalidReason`, and no entry exists. |
| port adapter, approval ID format | The adapter checks the approval ID against the ID format before the store. | Denied records with a malformed value (a control character, a value over the length limit, text that is not valid UTF-8): one denial entry says "malformed approval ID" and holds no part of the value. A denied record with a well-formed ID and the cause "unknown approval": the entry stores the ID. An allowed record with each malformed value: an error, and no entry. |
| port adapter, write | A failed append is an error, never nil. The tool entry and the reveal entry are one transaction. | A store that fails the append of an allowed record and of a denied record: an error, and no entry. A store that fails the second entry of a record with `RevealCount` 2: an error, and neither entry exists. |
| port adapter, `NewOrigin` | `NewOrigin` accepts `approvalID` alone and refuses every other partial block. | Build a block with only `approvalID`: accepted. Build a block with only the tool, the digest or the stage: refused. Build a block with only a hostile `approvalID`: refused by `checkOriginFields`. |
| store (`pkg/audit/agent_block_test.go`: `TestNewOriginRefusesHostileFields` at :228 and :336; `pkg/audit/audittest/chain.go` for the sqlite and postgres stores) | `audit.Entry.Validate` refuses an invalid reason (third layer). The store hashes the block and the reason, and takes the sequence number from the database in the same transaction. `AppendAll` writes all entries or none. | Append an entry with each hostile reason of the adapter row directly to the store: `ErrInvalidEntry`. Write two entries with the same body and different approval IDs and check that the hashes differ. Append from two instances at the same time and check for no gap and no duplicate. `AppendAll` with a valid entry and an invalid entry writes none. Strip `approvalID` from a stored entry and check that the chain check fails. |
| HTTP handler (`internal/api/audit/audit_test.go`) | The handler requires authentication, returns only the scopes that the caller may read, and answers 503 with `Retry-After: 5` during a database gap. | Read the entries of another namespace with a namespace token and check `audit.entry-not-found`. Tamper one agent entry and check that `GET /api/audit/check` names its sequence number. Block the database and check for 503. |

Each guard of the adapter has a removal test: a test that fails when the guard is removed (task 2.3).
