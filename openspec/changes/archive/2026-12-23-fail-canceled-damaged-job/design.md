## Context

`Store.CancelDamaged` changes only the columns of a job row that does not decode. No query of the server treats the end states `failed` and `canceled` in a different way.

## Decisions

1. **The store sets the end state.** `cancelRow` in `internal/store/jobstore/store.go` writes `failed`. Both databases use it.
2. **The service adds the reason.** `job.ReasonDamagedCancel` is in the answer. The caller's own reason is in the audit entry.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| service | `job:read` and `job:cancel` on the unit of the row, as before. | The hostile table of `TestServiceCancelsADamagedJobRefuses`. |
| store | The namespace, the fence and the damage are checked in the transaction, as before. | A row that decodes, the fence of another namespace, a stale fence, an entry of another namespace, a second cancel. |
