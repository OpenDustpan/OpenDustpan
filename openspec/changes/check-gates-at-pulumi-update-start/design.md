## Context

A Pulumi CLI makes two requests: the create and the start. The start gives the lease that saves state. The gates run at the create.

## Decisions

1. **One digest of all inputs.** The gate service returns a basis with each decision: the SHA-256 of the gate configuration of the unit, the stable unit ID, the principal, the groups, the fact document, the break-glass pass and the version of the engine. The same basis gives the same answer. So the start compares one value and does not list the reasons for a second check. A new input of the evaluation enters the digest at one place.
2. **The basis comes from the evaluation.** The guard computes it from the values that it gave to the engine. A second read after the decision could see a newer gate.
3. **The content counts.** The digest covers each object in full. A gate that a person deletes and makes again starts at version 1, so an ID and a version alone can repeat. The digest covers every input of the decision, including the break-glass pass and the stable ID of the unit.
4. **The access limits always run.** The start route has no other check of the access limits, and a limit writes no record when it allows.
5. **The store checks the configuration again.** The start gives the store the revision of the gate configuration that the check read. The store reads the configuration of the unit in the transaction of the start and refuses another revision. The handler then checks again, at most three times.
6. **A refusal ends the update only for its stable creator.** The service sets the status canceled and the reason. An update that did not start holds no lock, so nothing is freed. A second start answers with the wrong-state error and the reason. The end and its audit entry commit in one transaction. If either write fails, neither takes effect. The creator is the stable ID of the principal record, not the subject alone: a recycled subject is another principal, and an update with no stable creator ID is never ended. Three refusals leave the update: the refusal of a person who did not create it, because the gate can let the creator pass and `pulumi cancel` meets the same gate; an access limit or the job model, because they are about the caller; and a start with a job token, because a job must not end the update of a person. An update that nobody started blocks nothing.
7. **A job token is always evaluated.** Its start keeps the rule of today. The store check of decision 5 holds for it too.
8. **The lifetime.** The start refuses an update whose create is 24 hours old or older. An authorized human attempt also ends it, because no start of it can work again. A job token or another machine credential leaves it and ends no update. The service refuses and the handler ends, so the answer claims no end that was not stored. The answer shows the expiry time, the reason and how to recreate the update. The rule holds for each kind, also for a preview. The clock is the clock of the service.

## ADR check

- [ADR 224](../../../docs/adr/0224-gates-at-fixed-decision-points.md) decision 16 (owner) places the check "at the create of the update, before the CLI starts it". The current rule includes ADRs 241, 286, 313, 317, 335, 342, 353, 354, 377, 395, 448 and 486. Checking again at start when an input changes and the 24-hour lifetime extend that decision. [ADR 486](../../../docs/adr/0486-gates-are-checked-again-at-the-start-of-a-pulumi-update.md) records the owner's approval of 31 December 2026.
- ADR 395 decision 1 (owner, unchanged) says "A `deny` gate at `state.write` refuses a job-token write." Every job-token start still runs the gates.
- ADR 448 decisions 1 and 2 (owner, unchanged) give a CLI import the kind `apply` and refuse gates testing for `import` at this point. "The server does not read the kind from a header or from a field that the client sends." The start uses the stored kind.
- ADR 28 decision 6 (no owner tag) says "The server adds no other force-release route." The current rule includes ADRs 41, 151, 153, 210, 239 and 439. Ending an unstarted update releases no lock and adds no route.
- ADR 439 decision 16.3 (owner, unchanged) says "The release is the audited force-unlock with `unit:write-forced`" for a result after the lease. Decision 17 (lead) says "The cancel of a Pulumi update that runs normally keeps `unit:write`." Neither case changes.

## Structure

The basis and the revision are texts, because the list of public types that no caller reaches may not grow. Only the gate package computes them, and no route reads one from a request. The comparison in the gate package returns false for an empty value on either side. The admission of a start refuses a decision of a guard with an empty revision, because the store compares nothing for an empty one. Only the guard of a server whose store keeps no gates gives none.

## Contract

**Package gate**

```go
// RevisionOf returns the revision of cfg for a unit in the collection coll.
func RevisionOf(coll collection.Name, cfg Config) (string, error)

type Decision struct {
    // ... the fields of today
    Basis    string // digest of everything that the gates read, or empty
    Revision string // digest of the gate configuration of the unit, or empty
}
func (d Decision) SubjectID() string
func (d Decision) WithSubjectID(id string) Decision
func WithSubjectID(err error, id string) error

// GuardStateStart checks the access limits of w, then compares the basis of
// this moment with stored. It evaluates the gates when they differ. Errors:
// those of GuardStateWrite.
func (s *Service) GuardStateStart(ctx context.Context, w StateWrite, stored string) (Decision, error)
```

**Package stack**

```go
type Plan struct      { /* ... */ GateBasis string }
func (p Plan) WithCreatedByPrincipalID(id string) Plan
func (p Plan) CreatedByPrincipalID() string
type Update struct    { /* ... */ GateBasis, EndReason string }
func (u Update) CreatedByPrincipalID() string
func (u Update) WithCreatedByPrincipalID(id string) Update
func (u Update) ExpiredAt() time.Time
type StartedBy struct { /* ... */ GateRevision string }

var ErrGatesChanged  = errors.New("the gates changed before the start")
var ErrUpdateExpired = errors.New("the update was not started within 24 hours of its create: run the command again")
type ExpiredError struct { ID UpdateID; ExpiredAt time.Time }
func (*ExpiredError) Error() string
func (*ExpiredError) Unwrap() error

const StartLifetime = 24 * time.Hour

// RefuseExpired returns ErrUpdateExpired when u waited too long. It ends nothing.
func (s *Updates) RefuseExpired(u Update) error

// EndUnstarted ends an update that did not start as canceled with reason.
// The audit entry e commits in the transaction of the end.
// Errors: ErrUpdateNotFound, ErrWrongUpdateState, ErrConcurrentModification,
// audit.ErrInvalidEntry.
func (s *Updates) EndUnstarted(ctx context.Context, ref Ref, id UpdateID, reason string, e audit.Entry) (Update, error)
```

`UpdateStore.StartUpdate` also returns `ErrGatesChanged`, and then it stores nothing. The revision is an input of the start and is not stored. The service gives it to the store in the context, as it gives the lock pass:

```go
func WithGateRevision(ctx context.Context, revision string) context.Context
func GateRevisionFrom(ctx context.Context) string
```

**API**

| Route | New answer |
| --- | --- |
| `POST /api/stacks/{namespace}/{project}/{stack}/update/{updateID}` | 403 `gate.denied`, `gate.rule-failed` or `gate.unavailable`, as at the create |
| the same | 403 `gate.limited` when an access limit refuses the caller. The update stays unstarted |
| the same | 409 `update.expired`, with the expiry time, the reason and the command to run again |
| the same | 503 `gate.unavailable` after three changed revisions |

The authorization action stays `unit:write`.

**Schema, both dialects**, table `updates`:

| Column | Type | Default | Meaning |
| --- | --- | --- | --- |
| `gate_basis` | text | `''` | digest of the inputs of the create decision, 64 hex characters or empty |
| `end_reason` | text | `''` | why the server ended an update that did not start |
| `created_by_principal_id` | text | `''` | stable ID of the creator's principal record, or empty when it has none |

## Security

| Layer | Hostile case | Test |
| --- | --- | --- |
| Handler | Start after a deny gate was saved, by the creator and by another person | the start is refused and gives no lease |
| Handler | Start after a deny gate by a recycled subject with another stable ID, or by an update with no stable creator ID | the update stays not started |
| Gate service | A stored basis that is empty, short or of another unit | the gates are evaluated |
| Gate service | An input changes: actor, groups, labels, collection, target, policy, break-glass pass, fact document or engine | the basis differs and the gates are evaluated |
| Store | A gate commits after the check and before the start | `ErrGatesChanged`, and the update did not start |
| Service | A start at 24 hours exactly, and with a create time in the future | the first is refused; the second starts, because its age is not over the limit |
| Service | An expired update started by a job token or another machine credential | the start is refused and the update stays not started |
| Service | An expired update started by an authorized person | the start is refused, the update is canceled with the reason and an audit entry, and the answer shows expiry, reason and how to recreate |

Each refusal writes an audit entry with the outcome denied.

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| Evaluation | The store cannot take the record | 503. The update did not start and can start later |
| End of the refused update | The write fails | The start stays refused with the answer of the gate. The next start checks again, because the stored basis still differs |
| Audit entry of the end | The store refuses the entry | The end and its entry commit together, so the update did not end. A log line names the update. The start stays refused |
| Store check | The configuration cannot be read | The start fails. No lease exists |

## Risks

- The start of each CLI update reads the gate configuration two times: in the check, and in the transaction of the start. The check holds 16 round trips to PostgreSQL: 12 in the check and 4 in the transaction. The two reads are not one read, because the second one must see a gate that a person saves after the first. One statement now reads the gate configuration of all scopes of a unit, which saves 3 round trips at each check of a write. So an update cycle makes 13 more round trips (104 before, 117 now). The stable creator ID travels in the gate decision, so the check adds no extra read for it. `TestRoundTripsOfRequests` holds the measured budget.
- The digest does not cover a rule that depends on the time of day. The facts of `state.write` hold no time.
