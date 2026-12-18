## 1. Implementation

- [x] 1.1 Carry the switch value of the admit step in the request context and use it in the gate. Check: `TestGateUsesSwitchOfContext` and `TestAdmitCarriesOnlyASuccessfulSwitchRead` pass.
- [x] 1.2 Lower the round-trip budgets by the extra gate read. Check: `TestRoundTripsOfRequests` passes.
- [x] 1.3 Tell the docs page when a change of the switch applies. Check: `make docs-lint`.
