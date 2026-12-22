## Context

`Service.ReceiveEvent` checks a delivery and stores a receipt. The effect of an event is a durable operation. The start of that operation must survive a stop of the server at each point after the answer.

## Structure

The receipt carries the start request (`EventReceipt.Start`), and the port has one method that writes both. There is no method that marks a receipt as handled and no second step, so the state "receipt without its operation" cannot exist after a commit.

A planner gets the event only after `ReceiveEvent` did each check. The service builds the start key itself. It replaces a key that a planner sets, so a planner cannot choose a key that is not covered by the signature.

## Contract

Package `pkg/forge`:

```go
type Config struct {
	EventPlanners map[EventKind]func(ev Event, kind Kind, apiAddress string) (durable.StartRequest, bool, error)
	// the other fields do not change
}
```

Package `internal/githostevent`:

```go
type Hint struct {
	Forge          forge.Kind `json:"forge"`
	APIAddress     string     `json:"apiAddress"`
	InstallationID string     `json:"installationID"`
	RepoID         string     `json:"repoID"`
	Repo           string     `json:"repo"`
	ReviewID       string     `json:"reviewID"`
	DeliveryID     string     `json:"deliveryID"`
}

func PlanHint(kind durable.Kind, version int) func(forge.Event, forge.Kind, string) (durable.StartRequest, bool, error)
func ParseHint(input []byte) (Hint, error) // forge.ErrInvalid
```

- The hint is not a part of the public SDK, so it is in `internal/`.
- `Config.EventPlanners`: nil means no consumer. The kind and the address come from the registration that verified the event.
- `EventReceipt.Start *durable.StartRequest`: nil means no operation.
- `ReceiptStore.RecordEventReceipt(ctx, r) (bool, error)`: the signature does not change. It returns `ErrInvalid` for a start request that is not valid, `durable.ErrKeyConflict` for a start key that names an operation of another kind, `ErrEventHandled` when the operation exists already, and `ErrReceiptsFull` at the bound. Each error stores no receipt and starts no operation.
- `forge.Event` gets `RepoID`, the stable ID of the repository. `Repo` is its name, for the calls that take a name.
- The input is at most `MaxEventInputBytes` (4096).
- The new reason `already-handled` counts a delivery whose operation exists and whose receipt expired.
- `NewService` refuses a nil planner and a planner for a ping, which names no object.
- An operation takes a fence, and reads the installation map and the primary installation again. A failover can happen after the checks of the intake.
- The start key is `git-host-event/<forge kind>/<hex SHA-256 of the body>`.

No table and no column changes.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Adapter, the event name | No signature covers the header with the event name, so the body must be the one of the named event. | `TestParseEventVerifier` ("pull request body named ping", "ping body named pull request") |
| Service, before the plan | A planner sees only an event that passed the signature and the installation map. The primary check comes before the plan too. | `TestAnEventThatFailsACheckIsNotPlanned` |
| Service, the planner input | The kind and the address of the Git host come from the registration, never from the body. | `TestThePlannerGetsTheAddressOfTheRegistration` |
| Service, the plan | A failed plan, or an operation that is not valid, refuses the delivery and sends no receipt to the store. | `TestReceiveEventThatCannotBePlannedIsRefused` |
| Service, the key | The key holds the digest of the signed body, not the delivery ID. | `TestReceiveEventStartsTheOperationOfItsPlanner` |
| Store | The adapter checks the start request again, and the unique start key refuses a second operation after the receipt is purged. | "a receipt whose operation does not start stores nothing", "a receipt whose operation exists is refused and stores nothing", "a receipt with a large input stores nothing" |
| Operation, the input | `ParseHint` refuses input that is not the exact encoding of one hint, or a field with another form. It checks the form only. | `TestParseHintRefusesHostileInput` |

## Risks

- A planner runs in the request of the delivery. Its contract allows no call to a store or a Git host, so it adds no wait.
- No statement of the store deletes an operation today (`rg -i "DELETE FROM durable_operations" internal/store/*/queries.sql` gives no line), so a replay of a signed body starts no second operation in the same database. A restore into a new database has neither the receipts nor the ended operations, so a replay can start one there. If a later change deletes old operations, a replay can start one again. The operation reads the current object through the API before it acts, so such a replay acts on the current state and never on the state of the old event.
- The rows of ended operations stay, as for each other kind of operation. The bound of the receipts limits the starts to about 100000 in 24 hours, and the input limit keeps each row small. A later purge of ended operations must keep the digests, or accept the replay above.
- An operation that ended with an error does not run again from a redelivery. The delivery shows the reason `already-handled`. A new event of the same object, for example a new comment or a new push, starts a new operation.
- A restore empties the receipts, puts the data back to the time of the backup and keeps the operations. A redelivery of an event after the restore then shows `already-handled`, and the restored data does not get its effect. Each consumer reads the current object from the Git host, so the catch-up read at the start of the server (ADR 299 decision 29) is the recovery, and not a redelivery. The change that adds that read owns it.
