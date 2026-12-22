## Structure

- **`outputshare.Selection` has unexported fields.** `EachPlain` and `OnlyNamed` make it
  and check each name. A `Rule` holds one. The zero value shares nothing, so a code path that
  forgets to fill it denies.
- **The decision is a set of names.** The reader loads the outputs, and then gives the name
  and the secret mark of each one to the final check. The checker reads the live rules and
  answers the names that they share. So three facts come from one read of the rules: what the
  answer holds, what the audit entry says, and which rule gave each name. A rule that somebody
  narrows during the load has its new names. The zero `Decision` shares nothing.
- **`Find` returns each match.** One rule can share a part of what another rule shares. The
  union of all matches does not depend on the order of the IDs.

No structure stops an adapter that ignores the decision: the TFE-compatible API writes its own
resource, with the field `detailed-type`, and a principal can read a secret value there. So
`TestJobReadsNamedOutputs` guards each outputs route, and it fails when a route does not use the
decision.

## Contract

```go
// pkg/outputshare
const (
	MaxOutputNames     = 100 // in each list of a rule
	MaxOutputNameBytes = 256
)

// Selection says which root outputs a rule shares.
type Selection struct{ /* unexported */ }

func EachPlain(secret []string) (Selection, error)        // ErrInvalid
func OnlyNamed(plain, secret []string) (Selection, error) // ErrInvalid, also for no name at all

func (s Selection) SharesEachPlain() bool
func (s Selection) Plain() []string  // sorted
func (s Selection) Secret() []string // sorted

// Rule gets Shares Selection and Version int (1 or more).

// OutputName is a loaded output with no value.
type OutputName struct {
	Name   string
	Secret bool
}

// ReadRequest gets Loaded []OutputName: the outputs that the caller loaded and wants to
// answer. It is empty for a check before the load.

// Decision keeps Kind and Secrets, and gets Rules []ID in place of Rule: each rule that gave
// a name of the answer, sorted.

// Shares reports whether the answer may hold the output of Loaded with this name. A read by a
// principal and a read by a job of its own unit share each name of Loaded.
func (d Decision) Shares(name string) bool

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

What a job of another unit gets for one output. With more than one rule, one rule that shares
the output is enough.

| Output in the state | The rule shares each plain output | The output is in `outputs` | The output is in `secretOutputs` | In no list of a rule with lists |
| --- | --- | --- | --- | --- |
| Plain | Name and value | Name and value | Name and value | Left out |
| Secret | Left out | Left out | Name and secret mark | Left out |

On main, a job gets the name and the mark of each secret output. This change leaves out a secret
output that no rule names, because ADR 393 decision 5 shares it only when the rule names it. A
plain output whose object holds a secret keeps the marker of the secret, as today.

These reads do not change: a read by a principal, a read of an older state version, and a read
by a job of its own unit.

**One output by its name** (`GET /api/v2/state-version-outputs/{id}`), for a job of another unit:

- The handler calls the checker for each name, also for one that the state does not have. Then
  `Loaded` is empty. So an output that no rule shares and an output that does not exist do the
  same work, write the same kind of entry and answer the same 404.
- The handler does not set `Secrets` for a job. On main it does, so a job gets 403 for a secret
  output and 404 for an unknown name, and it can probe for the names of secret outputs.
- A secret output that a rule names answers 403, as today. The job knows its name from the list.
- Neither 404 counts as a denial, so the limit of denials does not tell the two apart.

Routes, for a unit, a collection and a namespace as the producer:

| Method and path | Action | Answer |
| --- | --- | --- |
| `POST .../sharing-rules` | `unit:manage-sharing` | 201 and `ETag` |
| `GET .../sharing-rules` | the `read-access` action of the object, as today | 200 |
| `GET .../sharing-rules/{rule_id}` | the same | 200 and `ETag` |
| `PUT .../sharing-rules/{rule_id}` | `unit:manage-sharing` | 200 and `ETag`. Needs `If-Match`: 428 with none, 412 for an old one. |

The body of `POST` has `consumer`, `outputs` and `secretOutputs`. The body of `PUT` has the
last two. With no `outputs`, the rule shares each plain output. An empty `outputs` shares no plain
output, and then `secretOutputs` must have a name: a rule that shares nothing answers 400, and a
delete is the way to end the sharing.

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
state `secret` and is not shared: the warning `secret-output-not-shared` names it.

The route makes the states in this order:

1. A rule of a collection or a namespace: `unknown` for each name, with no read.
2. The authorizer checks `unit:read-outputs` of the caller. Without it, each name is `unknown`.
   The check writes no denial entry, because the caller did not ask for the outputs. It comes
   first, so a caller without the action does not learn that no state exists.
3. A unit with no state: `not-found` for each name.
4. Each other error, for example a state that the client encrypted, that moved or that is too
   large: `unknown` for each name. The log has the error.

The save commits before the read of the states. So an error of the read never changes the status
of a save.

Stored schema, both dialects. `output_sharing_rules` gets `shares_each_plain` (SQLite `INTEGER`
0 or 1, PostgreSQL `BOOLEAN`, not null, no default) and `version` (integer, 1 or more). NEW table
`output_sharing_rule_outputs`: `namespace`, `rule_id`, `name` (text) and `secret` (as
`shares_each_plain`). Primary key: the first three columns, so one name is in one list only.
Foreign key: the rule, with a delete in the same transaction. The new table is in
`backup.Tables` and in the portable spec. The rule of a new unit shares each plain output.

## Audit

The entry of a save, a change and a delete lists the names of both lists. The entry of a change
holds the lists before and after. The checker writes the entry of a read by a job in the final
check, as on main. The entry lists the names that the answer holds, and each rule that gave one
of them. A read that shares no output lists none. No entry holds a value.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Body | handler | strict decode, both limits, the text check of `internal/textbody` | `TestRuleOutputsHostile` |
| Names | domain | the rules of `Selection`: empty, too long, a control rune, a name in both lists | `TestSelection` |
| Change | service | `unit:manage-sharing` on the producer of the route | `TestReplaceRuleAuthority` |
| States of a rule | handler | no fact of the state without `unit:read-outputs` | `TestRuleStatesUnknown` |
| Stored row | store | constraints, and a row that fails `Rule.Validate` never matches | `outputsharetest` hostile rows |
| Read by a job | domain | the zero `Decision` and a name that was not in `Loaded` share nothing | `TestDecisionShares` |
| Read by a job | checker | the live rules at the final check, and the union of the matches | `TestJobReadNarrowedRule` |
| Read by a job | each outputs route | an output that no rule shares is in no answer, and one name answers the same 404 as an unknown name | `TestJobReadsNamedOutputs`, one row for each route |

Each check stays when another layer has the same check, with a comment that says so.
