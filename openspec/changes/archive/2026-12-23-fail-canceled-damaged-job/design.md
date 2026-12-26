## Context

`Store.CancelDamaged` changes only the columns of a job row that does not decode. No query of the server treats the end states `failed` and `canceled` in a different way.

## Decisions

1. **The store sets the end state.** `cancelRow` in `internal/store/jobstore/store.go` writes `failed`. Both databases use it.
2. **The service adds the reason.** `job.ReasonDamagedCancel` is in the answer. The caller's own reason is in the audit entry.
3. **The wrapper of the route names the unit.** The 409 has the unit that the resolver found in the inventory. The refusal of a handler alone names no unit, because no check of the caller is certain there. The unit is in `errorArgs`, because the generated clients pass on only that member of an error.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| service | `job:read` and `job:cancel` on the unit of the row, as before. | The hostile table of `TestServiceCancelsADamagedJobRefuses`. |
| store | The namespace, the fence and the damage are checked in the transaction, as before. | A row that decodes, the fence of another namespace, a stale fence, an entry of another namespace, a second cancel. |
| wrapper | A check of `job:read` on the unit directly before the answer names it. | `TestDamagedRefusalChecksTheReadItself`: no right, `job:cancel` only, another unit, an authorizer that fails. |
| answer | The state is on the list of known states, or it is absent. | `TestDamagedRefusalNamesOnlyAKnownState`. |
| handler | The refusal of a handler names no unit. | `TestDamagedJobHandlersRefuseWithoutTheWrapper`. |
