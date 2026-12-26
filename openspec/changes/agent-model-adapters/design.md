## Context

The connection document of ADR 129 names a format and the fields that differ between servers. An adapter turns the model port of ADR 121 into HTTP calls for one format. This change builds the two first adapters, the guard on their connections, and the secret filter that the whole agent path needs.

## Decisions

1. Each format is one package: `pkg/modeladapter/chatcompletions` and `pkg/modeladapter/messages`. Both import `net/http` and `encoding/json` only. Both are outside the domain packages of the depguard rule, as ADR 129 decision 8 says.
2. The NEW function `agent.NewModel` picks the adapter by the existing method `ConnectionSpec.Format` (internal/agent/connection.go:713) from a fixed map. An unknown format fails closed with `ErrFormatNotSupported`. No code path names a provider or a host.
3. The request body is built as an ordered structure and written in canonical JSON, so the bytes of the tool catalog and the prefix stay the same between requests (decisions 14 and 20).
4. `providerFields` is merged by the rule of decision 21, after the adapter writes its own fields. The owned paths are a fixed list in the NEW file pkg/modeladapter/owned.go. The NEW validation function `OwnedPathConflict(spec)` is called by the existing function ParseConnectionSpec (internal/agent/connection.go:291), so this check has one source. The change agent-connection-document-and-secrets is archived on main without this function, so this change adds it and the call in its task 2.1.
5. The conversation key follows decision 19: the first 26 characters of the lower-case base32 of HMAC-SHA256 over the ID of the first run. The HMAC key is a row in a table with one row and a unique key, inserted with `ON CONFLICT DO NOTHING` and then read, at start and before any route is served. No route reads or rotates it.
6. The dial guard is a `net.Dialer.Control` function on a client that the adapter owns. It checks each resolved address: the always-denied list first, then a public address or a CIDR entry on its port (decision 27). The client has `Proxy: nil`, `CheckRedirect` that returns `http.ErrUseLastResponse`, a call timeout of 10 minutes, a stream idle timeout of 2 minutes and a body limit of 4 MiB (decision 28). The client closes idle connections when the allowlist changes.
7. The error mapping reads only the type and the code members of the error object of the answer body, and never its text. The table of decision 22 is data in the NEW file pkg/modeladapter/errors.go, and a table test covers each row.
8. The rate limit wait parses the four forms of decision 23 with one function and the clock of the adapter. A wait above 5 minutes returns `ErrModelRateLimited` with the wait, and the loop stops the run with `model-rate-limited`.
9. The adapters hold no secret filter. The filter is the change `agent-secret-filter` (ADR 129 decision 24). An adapter never logs or returns a secret value, and the answer of an adapter is the input of the filter.
10. The opaque part (decision 37) is a new part kind with the format name and the bytes. The store seals it with the run, turn and part as additional data. The filter of the later change never changes it. The transcript record of an opaque part holds its size and format only.
11. The run keeps the first-turn connection (decision 37; lead, 2026-12-08). `NewRun` and `Run` get the fields `Format`, `ModelName` and `BaseURL`: plain values, not a fingerprint, so the stop record names what changed. The fields hold no secret. The run stores the base URL only after `egress.CheckModelURL`, the check that the adapter runs at use. Main has no SQL adapter of `RunStore` and no run table (only the suite in internal/agent/agenttest/runs.go and its fake), so this change adds no column. The adapter that stores runs keeps the three fields and its schema file holds them, and the suite checks that they come back. A small port `ConnectionReader` in `TurnDeps` returns the current format, model and base URL of the connection of a run. The `check` step compares them with the stored values. A different value ends the run with `connection-changed` and writes one audit entry that names the old and the new values. An error of the reader fails closed: the run stops with a recorded reason, and does not continue.
12. `NewModel` lives in the composition package `pkg/dustpan`, not in `internal/agent` (lead, 2026-12-08). An adapter imports `internal/agent` to implement `agent.Model`, so `internal/agent` imports no adapter. `internal/agent` holds the port, the types and the stop reasons. Task 2.1 follows this decision.
13. The dial guard of the agent uses its own always-denied list, the list of ADR 129 decision 25 (lead, 2026-12-08). The shared list that `CheckAddr` and `CheckURL` use (webhooks, iCal feeds) does not change. Each list has a clear name and a comment that says it is a defense-in-depth layer and names the other layers. Loopback is denied by default. The agent reaches loopback only through an explicit egress allow rule that names the CIDR and the port (decision 36 example). The guard checks the resolved IP address when the connection opens. The metadata and link-local ranges stay always denied for the agent, also with an allow rule. Hostile tests, one for each layer: an agent dial with no rule to 127.0.0.1 is refused; an agent dial to 169.254.169.254 is refused, also with an allow rule; a DNS name that resolves to loopback with no rule is refused; the webhook `CheckURL` to 127.0.0.1 is still refused. Each has a check: remove the guard, see the test fail, put the guard back.
14. The HMAC key (lead, 2026-12-08): the ensure call runs in a hook in the start-up of `pkg/dustpan`; the port is in `internal/agent`, beside the other agent ports; the table is in the backup lists of both stores now (internal/store/sqlite/backup_columns.go, internal/store/postgres/backup.go); `make generate` runs, and the change commits only the files that it owns. The driver reports any unrelated generated diff to the lead and does not commit it. If the `sqlc diff` gate fails on a file that this change does not own, the driver stops and reports.
15. Decisions on the findings of the third driver run (lead, 2026-12-08):
    - `CheckModelURL` uses the agent list of decision 13. Loopback needs an allow rule that names the CIDR and the port. The metadata and link-local ranges are denied, also with a rule. Only the loopback tests of `CheckModelURL` on main change, to the allow-with-rule case. The tests of the webhook `CheckURL` stay. The hostile rows of decision 13 stay, and one row is added: `CheckModelURL` to 127.0.0.1 with no rule is refused.
    - The conversation key (ADR 129 decision 19): `Run` and `NewRun` get `Conversation RunID`, and `ModelRequest` carries it. A first run has its own ID as `Conversation`. Every other run takes the `Conversation` of its parent, never the ID of its parent. A conformance row shows that a grandchild run keeps the ID of the root.
    - The request ID of the server (decision 22): `ModelResponse` gets `RequestID`. The provider sends it, so it is untrusted. The adapter checks it with an allowlist of characters and a length limit, and drops a value that fails (it does not fix it). It removes CR and LF before it logs the value. The ledger column `providerRequestID` is a task of `agent-connection-probe`.
    - The audit entry of `connection-changed`: a port `ConnectionAuditor` in `TurnDeps`, in the pattern of `ToolAuditor`, with its suite. The entry has the kind `change`. A test shows that an error of the auditor stops the run (fail closed).
    - The HMAC key scope: "@server" in ADR 129 decision 19 is the installation scope. The key is sealed with `secret.InstallationScope("agent-hmac-key")` through the installation key store, whose associated data label is "@server" (pkg/secret/installation.go). `pkg/secret` does not change. This is not a difference from decision 19.
    - The check of the base URL at the creation of a run: no change on main or in `openspec/changes` adds the start route of a run. This change checks the base URL at use (`NewModel`). The check with `CheckModelURL` at the creation of a run is an open follow-up for the lead: the change that adds the start route of a run holds the task.
    - The creation of the HMAC key at start-up writes one audit entry: actor `@server`, action `agent:hmac-key:create`. It writes the entry only when the insert created the row, and none on the path of the conflict that does nothing. So two instances that start at the same time write one entry. A test covers both paths.
16. Where the code lives (worker, 2026-12-18). The check `sdk-surface` forbids a new line in its baseline, and a package under `pkg/` may not name a type of `internal/agent` in its API. The adapters implement `agent.Model`, so they live in `internal/modeladapter/` and not in `pkg/modeladapter/`. `NewModel` lives in `internal/modeladapter/connect`. The dial guard check is the function `egress.CheckDialAddr` in `pkg/egress`, and `internal/modeladapter.NewDialGuard` wraps it for `net.Dialer.Control`. This is the only place that keeps the `sdk-surface` baseline unchanged and adds no new SDK surface: a package in `pkg/` would have to export `internal/agent` types or copy them into a new public API. ADR 129 decision 8 names `pkg/modeladapter`, so it needs an amendment by the owner. This change does not edit the ADR.

### Implementation notes for decisions 14 and 15

The startup step opens the stored key and checks its length before the server
accepts requests. Only an empty table permits creation. A read or open error
stops startup with a fixed message that names the cause. An operator can
correct the store or wrapper and retry without a key change. In confirmed
maintenance mode the error goes to the log and the start continues, because an
operator needs the restore routes to replace a row that does not open.
The row is an access table, like `installation_secret_keys`: a restore that
kept the installation keys and took the row of the backup would leave a row
that no key opens. The staged check refuses a row with a wrong length or with
no installation key beside it. The insert and its creation entry
commit together. Each contender reads the committed row in a new statement.
These implementation choices follow the [PostgreSQL Read Committed rules](https://www.postgresql.org/docs/18/transaction-iso.html#XACT-READ-COMMITTED)
and use [Go crypto/rand.Read](https://pkg.go.dev/crypto/rand#Read) for the random bytes.

Agent implementation choice for dev (ADR 237 decision 10, ADR 238 decision 5
and ADR 253). Only production startup creates a missing key. Sealing even
one new secret on a fresh dev installation would make its backup depend on
the dev key file. Production refuses that file. The explicit dev restore
flag permits removal of dev identities and grants. It cannot change which
keys production can open. I found no supported operator call to rewrap
the installation key. Keep the fresh dev restore path and leave operations
that require a missing key unavailable. Both kinds still validate stored
keys. A dev backup with existing sealed data still needs a compatible key.
The [Vault dev server](https://developer.hashicorp.com/vault/docs/concepts/dev-server)
is a precedent for keeping trial key handling separate from production.
Automatic creation in dev remains open.

Agent implementation choice for production recovery (ADR 38, ADR 64 and
`pkg/dustpan/auditchain.go`): if the key is absent, read the installation
state directly before sealing. Only confirmed maintenance mode defers
creation. Startup accepts this result so that approval and restore remain
available. The key service still reports that the key is unavailable.
A failed state read or an unknown state stops startup. Both stores retain
their transaction checks if maintenance starts after the read.
There is no shared exit hook for approval, cancellation and operator exit.
Use the next writable start, even if maintenance ends just after the read.
This costs a restart and avoids a second writer in the recovery paths.
See also the [PostgreSQL read-only transaction rules](https://www.postgresql.org/docs/18/sql-set-transaction.html).

## Structure

```go
// internal/agent/model.go (additions)
type PartOpaque struct { Format string; Bytes []byte }

var ErrModelQuota = errors.New("agent: model quota")

const (
    StopModelQuota        StopReason = "model-quota"
    StopModelRateLimited  StopReason = "model-rate-limited"
    StopConnectionChanged StopReason = "connection-changed"
)

// pkg/dustpan/connect.go (design decision 12)
func NewModel(spec ConnectionSpec, open func(context.Context, SecretRef) ([]byte, error),
    guard egress.DialGuard, clk clock.Clock, log *slog.Logger) (Model, error)

// pkg/egress
type DialGuard interface { Control(network, address string, c syscall.RawConn) error }
func NewDialGuard(allow Allowlist, publicOnly bool) DialGuard
```

## Contract

No new route. The adapters send HTTP requests to the base address of the document. The answers map to the model port as decision 22 says. The token use, the cache read tokens and the cache write tokens of each call go to the ledger (ADR 120 decision 20).

## Risks

- A server may accept a request that the adapter built and still behave in a way that the format does not say. The probe of a later change shows this; the adapters do not guess.
- DNS rebinding of an allowed host name to an allowed CIDR is accepted by decision 27, with its reasons.

## Layers (defense in depth)

| Input | Layer | Guard | Hostile test (fails when the guard is removed) |
|---|---|---|---|
| model answer body | Boundary | Body limit 4 MiB, strict decode, unknown stop value fails closed | `TestAdapter_OversizeAnswer`, `TestAdapter_UnknownStop` |
| opaque part | Store | Sealed with additional data; the readable record holds size and format only | `TestOpaque_RoundTripByteForByte`, `TestOpaque_RecordHoldsSizeAndFormatOnly` |
| `providerFields` | Boundary | Owned-path check at each level | `TestProviderFields_OwnedPath_Table` (each owned path, a value that is not an object above an owned path) |
| `providerFields` | Use | The deep merge never writes over an adapter value | `TestMerge_NeverOverwritesOwned` |
| end-user field | Boundary and use | `user`, `safety_identifier`, `metadata.user_id` and subject headers refused; adapter never sends one | `TestNoEndUserField` |
| connection address | Use | Dial guard on each resolved address; always-denied list first | `TestDialGuard_DeniedAddress_Table`, `TestDialGuard_Rebinding` |
| redirect and proxy | Use | `ErrUseLastResponse`; `Proxy: nil` with `HTTP_PROXY` set in the test | `TestClient_NoRedirect`, `TestClient_IgnoresProxyEnv` |
| call time | Limit | 10 minute call, 2 minute stream idle | `TestClient_StreamIdleTimeout` |
| error body | Boundary | Mapping reads the type and the code members of the error object only | `TestErrorMapping_Table`, `TestErrorMapping_IgnoresText` |
| rate limit wait | Boundary | Four forms parsed; a wait above 5 minutes stops the run | `TestWait_Forms_Table`, `TestWait_AboveLimit` |
| conversation key | Boundary | No run ID, subject, namespace or name in the key | `TestConversationKey_NoIdentity` |
| HMAC key | Store | One row, unique key, never answered by a route | `TestHMACKey_TwoInstances`, `TestHMACKey_NoRoute` |
| credential | Use | Value read at the call, set in the header, never in a log or error | `TestAdapter_NoValueInLogOrError` |
| every guard | Fail closed | An error or an unknown value denies and writes an audit entry | `TestFailClosed_Table` |

Each check that looks redundant gets the comment: "Defense in depth: the validation of the document checks this too; this check stays so that a new caller cannot skip it."
