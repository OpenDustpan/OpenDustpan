## Structure

- **`outputshare.Selection` has unexported fields.** `EachPlain` and `OnlyNamed` make it
  and check each name. A `Rule` holds one. The zero value shares nothing, so a code path that
  forgets to fill it denies.
- **The decision is a set of names.** The reader loads the outputs, and then gives the name
  and the secret mark of each one to the final check. The checker reads the live rules and
  answers the names that they share. So three facts come from one read of the rules: what the
  answer holds, what the audit entry says, and which rule gave each name. A rule that somebody
  narrows during the load has its new names. The zero `Decision` shares nothing.
- **Each read by a job has two checks.** On main, only a Pulumi producer has a check before and
  after the load. A workspace has one check, before the load, so its names would come too late.
  The reader now uses both checks for each tool, and the entry names the state that it loaded.
  - A Pulumi read stays pinned to one completed checkpoint. A newer one does not refuse it, as the
    requirement "StableReadDuringCompletionRace" says. The final check reads the rules and the
    grants again.
  - A workspace read cannot pin its state. When a new state came in during the load, the reader
    answers `outputshare.ErrStateMoved` (409 `unit.state-moved`) with no entry.
  - The TFE-compatible routes keep the answer of main for a state that moved: 403. When the state
    moved before the check, the job lacks `unit:read` on the other unit. When it moved later, the
    checker denies with `CheckLatest`.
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

func AllPlain() Selection // each plain output, and no secret one

func (s Selection) SharesEachPlain() bool
func (s Selection) Plain() []string  // sorted
func (s Selection) Secret() []string // sorted

// Rule gets Shares Selection and Version int64 (1 or more).

// OutputName is a loaded output with no value.
type OutputName struct {
	Name   string
	Secret bool
}

// ReadRequest gets Loaded []OutputName: the outputs that the caller loaded and wants to
// answer. It is empty for a check before the load. Only a job of another unit uses it.
//
// ReadRequest gets Single bool: the route answers one output. When Loaded then holds a secret
// that a rule names, the checker denies with CheckSecrets.

// Decision keeps Kind and Secrets, and gets Rules []ID in place of Rule: each rule that gave
// a name of the answer, sorted.

// Shares reports whether the answer may hold the output of Loaded with this name. A read by a
// principal and a read by a job of its own unit have no filter: it answers true for each name.
func (d Decision) Shares(name string) bool

// Unfiltered makes the decision of a read that no rule limits. SharedBy makes the decision of a
// job read. The zero Decision shares nothing.
func Unfiltered(kind ReadKind, secrets bool) Decision
func SharedBy(kind ReadKind, rules []Rule, loaded []OutputName) Decision

// Shared gives each shared name in order, with the rules that share it, for the audit entry.
func (d Decision) Shared() iter.Seq2[string, []ID]

// Change is a change of the outputs that a rule shares.
type Change struct {
	Producer identity.Object
	ID       ID
	Version  int64
	Shares   Selection
}

type Store interface {
	// Find returns each rule that covers the producer and names the consumer, ordered by
	// ID. ErrNoRule when none matches, ErrInvalid as before. A stored rule that fails
	// Rule.Validate never matches.
	Find(ctx context.Context, producer, consumer Placement) ([]Rule, error)
	// Replace sets the selection of the rule c.ID of c.Producer at c.Version, and adds 1 to
	// the version. ErrNotFound, ErrConflict for another version, ErrInvalid,
	// namespace.ErrFenced. On every error the store changes nothing.
	Replace(ctx context.Context, c Change, fence namespace.Fence, e audit.Entry) (Rule, error)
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
output that no rule names, and the type of a secret output that a rule names, because the type of an
object names its keys. It leaves out the first because ADR 393 decision 5 shares it only when the rule names it. A
plain output whose object holds a secret keeps the marker of the secret, as today.

These reads do not change: a read by a principal, a read of an older state version, and a read
by a job of its own unit.

**One output by its name** (`GET /api/v2/state-version-outputs/{id}`), for a job of another unit:

- The handler calls the checker for each name, also for one that the state does not have. Then
  `Loaded` is empty. So an output that no rule shares and an output that does not exist do the
  same work, write the same kind of entry and answer the same 404.
- The handler does not set `Secrets` for a job. On main it does, so a job gets 403 for a secret
  output and 404 for an unknown name, and it can probe for the names of secret outputs.
- A secret output that a rule names answers 403, as today. The checker decides it (`Single`), so
  the refusal keeps its denied entry with `CheckSecrets` and counts toward the limit of denials.
  The job knows the name from the list.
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
  "warnings": [{"kind": "secret-output-shared", "message": "This rule shares 1 secret output: \"db_password\". This version sends no secret value to a job."}]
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

The body of a rule route has a limit of 512 KiB. The limit on main is 1 KiB, and two full lists need
more than 50 KiB. The switch of output sharing keeps its limit of 1 KiB.

Stored schema, both dialects. `output_sharing_rules` gets `shares_each_plain` (SQLite `INTEGER`
0 or 1, PostgreSQL `BOOLEAN`, not null, no default) and `version` (integer, 1 or more). NEW table
`output_sharing_rule_outputs`: `namespace`, `rule_id`, `name` (text) and `secret` (as
`shares_each_plain`). Primary key: the first three columns, so one name is in one list only.
Foreign key: the rule, with a delete in the same transaction. The new table is in
`backup.Tables` and in the portable spec. The rule of a new unit shares each plain output.

## Audit

The entry of a save, a change and a delete lists the names of both lists. The entry of a change
holds the lists before and after. The checker writes the entry of a read by a job in the final
check, as on main. No entry holds a value.

The entry of a read has one change with the key `outputs`. Its new value has one line for each
output of the answer: the name and the IDs of the rules that gave it. The reason names the unit
of the job, as on main. A second change with the key `rules` lists each rule that matched, so a read that
shares no output still says which rule allowed it.

A name can come from the state, and `audit.Entry` refuses a hidden character. So the entry holds each
name in the form of `strconv.QuoteToASCII`. A name of more than 256 bytes appears as its first 200
bytes and its SHA-256. A list of more than 1 MiB continues in the next change, with the key `outputs-2`, because an entry refuses a key that it has two times. After four such changes, a
change with the key `outputs-more` holds the number of the other outputs and the SHA-256 of their lines. An entry
has at most 256 changes, and a state can hold more names than fit. So no name and no number of
outputs can make the append fail, and a read that works on main still works.

`Selection` refuses each character that `ident.IsHiddenRune` reports and text that is not valid
UTF-8. An output with such a name is shared only by a rule that shares each plain output.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Body | handler | strict decode, both limits, the text check of `internal/textbody` | `TestRuleOutputsHostile` |
| Names | domain | the rules of `Selection`: empty, too long, a hidden character, not UTF-8, a name in both lists | `TestSelection` |
| Change | service | `unit:manage-sharing` on the producer of the route | `TestReplaceRuleAuthority` |
| States of a rule | handler | no fact of the state without `unit:read-outputs` | `TestRuleStatesUnknown` |
| Stored row | store | constraints, and a row that fails `Rule.Validate` never matches | `outputsharetest` hostile rows |
| Read by a job | domain | the zero `Decision` and a name that was not in `Loaded` share nothing | `TestDecisionShares` |
| Read by a job | checker | the live rules at the final check, and the union of the matches | `TestJobReadNarrowedRule` |
| Name from the state | checker | a hostile name is escaped in the entry | `TestJobReadHostileName` |
| Read by a job | each outputs route | an output that no rule shares is in no answer, and one name answers the same 404 as an unknown name | `TestJobReadsNamedOutputs`, one row for each route and each tool |

Each check stays when another layer has the same check, with a comment that says so.
