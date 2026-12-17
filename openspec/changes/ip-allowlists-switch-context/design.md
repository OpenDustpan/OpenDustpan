## Context

The admit step reads `ipAllowlist.enabled` one time for each credentialed request. The gate of each object check read it again.

## Decisions

1. **The context carries the value.** `ipallow.WithSwitch` stores the value and the time of the read. The gate trusts it for 30 seconds.
2. **Fail closed.** No value, a stale value or a future value means the gate reads the switch. An unreadable switch denies.

## Contract

| Item | Value |
| --- | --- |
| Function | `ipallow.WithSwitch(ctx, on, at)` in `pkg/ipallow/switch_ctx.go`. |
| Maximum age | 30 seconds. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Gate | Age check of the value. | `TestGateIgnoresStaleOrFutureSwitchOfContext` |
| Gate | A carried "on" still checks the list. | `TestGateUsesSwitchOfContext` |
| Admit | A failed read stores no value. | `TestAdmitCarriesOnlyASuccessfulSwitchRead` |
