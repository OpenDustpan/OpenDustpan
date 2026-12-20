Issue: #3089.

## Why

**Persona: operator.** An operator reads the installation audit log (`@server`) to learn why the server refused to open a secret item, for example a sealed plan.

The user path:

1. **API.** A tool reads a sealed item. The server reads the stored record of the item key. The record names no valid blob (no blob key, or a version or a size out of range). The read fails closed.
2. **API.** The operator reads `GET /api/dustpan/v1/audit?organization=@server`.
3. **Docs page.** `docs/guides/audit-log.md`, the section on blob refusals.

| Error | What the person sees now | The command that helps |
| --- | --- | --- |
| A record with no blob key | The read fails. The audit log holds no entry, so the operator cannot see why. | `GET /api/dustpan/v1/audit?organization=@server` |

Evidence on main:

- `internal/store/codec/itemkey.go` `itemKeyBlobInfo` refuses such a row with `secret.ErrInvalidItemRef`. `pkg/secret/itemsealer.go` `openItemKey` returns that error with no record: `if err != nil { return nil, "", fmt.Errorf("item key of %s: %w", ref, err) }`.
- `openItemKey` then builds the key with `s.blobs.Key(...)`. A record with no attempt part fails there with `ErrInvalidItemRef`, also with no record.
- `pkg/secret/itemkeyblob.go` `ItemKeyBlobs.Get` refuses blob info that does not name the key, with no record. Only a digest mismatch writes an entry (`blob:mismatch`).

## What changes

- `scopeaudit.IntegrityRecorder` gets `RecordInvalidRecord(ctx, ns, op)`. The audit recorder writes one entry: kind `security`, outcome `denied`, action `blob:invalid-record`, scope `@server`, object the namespace ID, reason `item key blob get refused: the stored record names no valid blob`. Only the operation `get` is valid.
- Each layer that refuses such a record writes the entry:
  - the sealer, when the index refuses the stored record;
  - `ItemKeyBlobs.KeyOfRecord` (new), which the sealer uses in place of `Key`;
  - `ItemKeyBlobs.Get`, when the blob info does not name the key.
- A failed record still refuses the read, and the error names both.
- The answer to the caller does not change.

## ADR check

- ADR 250 decision 5 (owner), extended by ADR 396: "Fail closed. On an error or an unknown value, deny. Write the denial to the audit log." The read already failed closed. This change writes the denial. ADR 396 adds that a CLI usage error has no entry; this refusal happens in the server, so it gets one.
- ADR 382 (owner): a repeatable domain refusal goes through the denial limiter. A caller cannot cause this refusal: only a changed record does, and no request names it. So it keeps one entry for each refusal, like `blob:mismatch` (ADR 382 consequences: "A domain refusal that a caller cannot repeat keeps one entry for each refusal").

## Open questions

none

## Considered questions

- A new action or `blob:mismatch`: a mismatch says that the bytes do not match the record. Here the record itself is wrong, so the entry has its own action and its real reason.
- The namespace of an index refusal: the record could not be read, so the sealer reads the namespace of the reference again. When that read fails too, the error names both failures and no entry is written; the read still fails closed.
- Each layer writes only when it refuses. The layers run one after the other and stop at the first refusal, so one read writes one entry.
