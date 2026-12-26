# Tasks

First pull request: the count of the server.

- [x] 1. The port in `pkg/job` with its errors, and conformance cases for each scenario on the memory store, SQLite and PostgreSQL.
- [x] 2. The check in `DurableClaimer.Finish`, with a test for each guard: a missing port, an error, a count that is not possible, a count below 0 and a count above 0.
- [x] 3. The adapters for Pulumi and OpenTofu, with a hostile table: text that is not JSON, an encrypted state, an entry with no mode, and data sources only.
- [x] 4. The wiring in `pkg/dustpan`, and an e2e step: a full destroy ends `succeeded`, and a partial one ends `failed` with the count.
- [x] 5. The jobs reference page.

Second pull request: the count of the runner.

- [x] 6. The count in the request that ends a phase, its limits, and its use by the server only for a state that the client encrypted.
- [x] 7. The count in the launcher with the name of the state, and an e2e step with a client-encrypted state and with a configuration that uses another state.
- [x] 8. The source of the count in the job document and in the reference page.
