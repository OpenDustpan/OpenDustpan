## Context

`Service.ReceiveEvent` checks a delivery and stores a receipt. The effect of an event is a durable operation. The start of that operation must survive a stop of the server at each point after the answer.

## Structure

The receipt carries the start request (`EventReceipt.Start`), and the port has one method that writes both. There is no method that marks a receipt as handled and no second step, so the state "receipt without its operation" cannot exist after a commit.

A planner gets the event only after `ReceiveEvent` did each check. The service builds the start key itself. A planner returns `EventOperation`, which has no key field, so a planner cannot choose a key that is not covered by the signature.

## Contract

Package `pkg/forge`:

```go
type EventOperation struct {
	Kind    durable.Kind
	Version int
	Input   []byte
}

type VerifiedEvent struct {
	Event

	Forge      Kind
	APIAddress string // of the registration that verified the event
}

type EventPlanner func(ev VerifiedEvent) (EventOperation, bool, error)

type EventHint struct {
	Forge          Kind   `json:"forge"`
	InstallationID string `json:"installationID"`
	Repo           string `json:"repo"`
	ReviewID       string `json:"reviewID"`
	DeliveryID     string `json:"deliveryID"`
}

func HintPlanner(kind durable.Kind, version int) EventPlanner
func ParseEventHint(input []byte) (EventHint, error) // ErrInvalid
```

- `Config.EventPlanners map[EventKind]EventPlanner`: nil means no consumer.
- `EventReceipt.Start *durable.StartRequest`: nil means no operation.
- `ReceiptStore.RecordEventReceipt(ctx, r) (bool, error)`: the signature does not change. It returns `ErrInvalid` for a start request that is not valid, `durable.ErrKeyConflict` for a start key that names an operation of another kind, and `ErrReceiptsFull` at the bound. Each error stores no receipt and starts no operation.
- The start key is `git-host-event/<forge kind>/<hex SHA-256 of the body>`.

No table and no column changes.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Service, before the plan | A planner sees only an event that passed the signature, the installation map and the primary check. | `TestAnEventThatFailsACheckIsNotPlanned` |
| Service, the planner input | The kind and the address of the Git host come from the registration, never from the body. | `TestThePlannerGetsTheAddressOfTheRegistration` |
| Service, the plan | A failed plan, or an operation that is not valid, refuses the delivery and sends no receipt to the store. | `TestReceiveEventThatCannotBePlannedIsRefused` |
| Service, the key | The key holds the digest of the signed body, not the delivery ID. | `TestReceiveEventStartsTheOperationOfItsPlanner` |
| Store | The adapter checks the start request again, and the unique start key refuses a second operation after the receipt is purged. | "a receipt whose operation does not start stores nothing", "a receipt whose start key exists starts no second operation" |
| Operation, the input | `ParseEventHint` refuses input that is not one complete hint. | `TestParseEventHintRefusesHostileInput` |

## Risks

- A planner runs in the request of the delivery. Its contract allows no call to a store or a Git host, so it adds no wait.
- No statement of the store deletes an operation today (`rg -i "DELETE FROM durable_operations" internal/store/*/queries.sql` gives no line), so a replay of a signed body never starts a second operation. If a later change deletes old operations, a replay can start one again. The operation reads the current object through the API before it acts, so such a replay acts on the current state and never on the state of the old event.
