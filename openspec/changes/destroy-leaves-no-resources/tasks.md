# Tasks

- [ ] 1. The port in `pkg/job` with its errors, and conformance cases for each scenario on the memory store, SQLite and PostgreSQL. The cases come first and fail.
- [ ] 2. The check in `DurableClaimer.Finish`, with a test for each guard: a missing port, an error, and a count above 0.
- [ ] 3. The adapters for Pulumi and OpenTofu, with a hostile table: text that is not JSON, an encrypted state, an entry with no mode, and data sources only.
- [ ] 4. The wiring in `pkg/dustpan`, and an e2e step for each tool: a full destroy ends `succeeded`, a partial one ends `failed` with the count.
- [ ] 5. The jobs reference page.
- [ ] 6. The answer of open question 1 in the spec, with its scenario.
