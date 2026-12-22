## Structure

- **`outputshare.Selection` has unexported fields.** `EachPlain` and `OnlyNamed` make it
  and check each name. A `Rule` holds one. The zero value shares nothing, so a code path that
  forgets to fill it denies. "Each plain output" is a value that the caller must ask for with
  `EachPlain()`.
- **The decision carries the selection.** `Decision.Select(outputs)` is the only way from the
  outputs of a state to an answer. The type that an adapter writes is `outputshare.Shared`,
  which only `Select` makes. So the TFE-compatible API cannot drop the decision and still
  have something to write.
- **`Find` returns each match.** One rule can share a part of what another rule shares. The
  union of all matches does not depend on the order of the IDs.

## Contract

```go
// pkg/outputshare
const (
	MaxOutputNames     = 100 // in each list of a rule
	MaxOutputNameBytes = 256
)

// Selection says which root outputs a rule shares.
type Selection struct{ /* unexported */ }

func EachPlain(secret []string) (Selection, error)          // ErrInvalid
func OnlyNamed(plain, secret []string) (Selection, error)   // ErrInvalid

func (s Selection) SharesEachPlain() bool
func (s Selection) Plain() []string  // sorted
func (s Selection) Secret() []string // sorted

// Rule gets Shares Selection and Version int (1 or more).

// Decision gets Rules []ID in place of Rule ID, sorted.

// Select answers what the decision shares of the outputs. For a read by a principal it
// answers each output, as before.
func (d Decision) Select(outputs []Output) Shared

// Shared is the outputs of an answer. A secret output has no value.
type Shared struct{ /* unexported */ }

func (s Shared) Outputs() []Output
func (s Shared) Output(name string) (Output, bool)

type Store interface {
	// Find returns each rule that covers the producer and names the consumer, ordered by
	// ID. ErrNoRule when none matches, ErrInvalid as before. A stored rule that fails
	// Rule.Validate never matches.
	Find(ctx context.Context, producer, consumer Placement) ([]Rule, error)
	// Replace sets the selection of the rule id of producer at version, and adds 1 to
	// the version. ErrNotFound, ErrConflict for another version, ErrInvalid,
	// namespace.ErrFenced. On every error the store changes nothing.
	Replace(ctx context.Context, producer identity.Object, id ID, version int, s Selection,
		fence namespace.Fence, e audit.Entry) (Rule, error)
	// The other methods stay.
}

var ErrConflict = errors.New("sharing rule changed since the read")
```

What a job gets for one output, with the union of its rules:

| Output in the state | A rule shares each plain output | No such rule, the output is in `outputs` | No such rule, the output is in `secretOutputs` | In no list |
| --- | --- | --- | --- | --- |
| Plain | Name and value | Name and value | Name and value | Left out |
| Secret | Name and secret mark | Left out | Name and secret mark | Left out |

A rule that limits its outputs also hides the names that it does not share. A read of one
output that the rules do not share answers 404, as for an output that does not exist. A
plain output whose object holds a secret keeps the marker of the secret, as today.

Routes, for a unit, a collection and a namespace as the producer:

| Method and path | Action | Answer |
| --- | --- | --- |
| `POST .../sharing-rules` | `unit:manage-sharing` | 201 and `ETag` |
| `GET .../sharing-rules` | the `read-access` action of the object, as today | 200 |
| `GET .../sharing-rules/{rule_id}` | the same | 200 and `ETag` |
| `PUT .../sharing-rules/{rule_id}` | `unit:manage-sharing` | 200 and `ETag`. Needs `If-Match`: 428 with none, 412 for an old one. |

The body of `POST` has `consumer`, `outputs` and `secretOutputs`. The body of `PUT` has the
last two. With no `outputs`, the rule shares each plain output. An empty list shares none. An
empty `outputs` with an empty `secretOutputs` answers 400: a rule that shares nothing is a
mistake, and a delete is the way to end the sharing.

```json
{
  "id": "osr-0123456789",
  "consumer": {"kind": "unit", "namespace": "acme", "id": "stk-0123456789"},
  "sharesEachPlainOutput": false,
  "outputs": [{"name": "vpc_id", "state": "plain"}, {"name": "zone", "state": "not-found"}],
  "secretOutputs": [{"name": "db_password", "state": "secret", "valueDelivered": false}],
  "warnings": [{"code": "secret-output-shared", "message": "This rule shares 1 secret output: db_password. This version sends no secret value to a job."}]
}
```

`state` is `plain`, `secret`, `not-found` or `unknown`. A secret output in `outputs` has the
state `secret` and is not shared: the warning `secret-output-not-shared` names it. The state is
`unknown` when the caller has no `unit:read-outputs` on the producer, when the client encrypted
the state, and for a rule of a collection or a namespace. The route reads the state through the
`Reader`, so a refused read has the checks of each other read.

Stored schema, both dialects. `output_sharing_rules` gets `shares_each_plain` (SQLite `INTEGER`
0 or 1, PostgreSQL `BOOLEAN`, not null, no default) and `version` (integer, 1 or more). NEW table
`output_sharing_rule_outputs`: `namespace`, `rule_id`, `name` (text) and `secret` (as
`shares_each_plain`). Primary key: the first three columns, so one name is in one list only.
Foreign key: the rule, with a delete in the same transaction. The new table is in
`backup.Tables` and in the portable spec. The rule of a new unit shares each plain output.

## Audit

The entry of a save, a change and a delete lists the names of both lists. The entry of a change
holds the lists before and after. The entry of a read by a job lists the IDs of the rules and
the names that the answer holds. No entry holds a value.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Body | handler | strict decode, both limits, the text check of `internal/textbody` | `TestRuleOutputsHostile` |
| Names | domain | the rules of `Selection`: empty, too long, a control rune, a name in both lists | `TestSelection` |
| Change | service | `unit:manage-sharing` on the producer of the route | `TestReplaceRuleAuthority` |
| Stored row | store | constraints, and a row that fails `Rule.Validate` never matches | `outputsharetest` hostile rows |
| Read by a job | domain | `Decision.Select`, the zero selection shares nothing | `TestDecisionSelect` |
| Read by a job | each outputs route | an output that no rule names is in no answer | `TestJobReadsNamedOutputs`, one row for each route |

Each check stays when another layer has the same check, with a comment that says so.
