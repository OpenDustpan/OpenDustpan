# Design

## One reader of a plan

`plansummary.PlanReader` has one implementation for each tool. The jobs API uses them for the plan summary. The producer uses the same values from one function of the wiring, `planReaders`. So no second parser can count another way.

`internal/claimplan` answers another question from the plan of a job: does the plan read a data source. It stays.

## The unknown never becomes a count

The structure that prevents a wrong 0: `countsOf` makes the facts from a whole summary only, and it is the only function that sets `Available`. Each other way out of the producer returns an error. The gate service then sets the group to its zero value and adds a warning.

A summary with one action that the server does not know makes the whole plan unknown. A count without that action would be too low.

## Which plan

The producer reads the job by the ID of the change and takes the plan phase before the current phase. The decision of the job holds the binding of the plan that the reconcile saw. A job that plans again between the two reads has another plan ID, so the store refuses the decision.

The runner uploads both parts of a plan. The server can check the hash of each part, and cannot check that both describe the same plan. The counts are as good as the runner. The docs say so.

## Layers

| Input | Check | Test |
| --- | --- | --- |
| The change | The unit is in the change, and the change is a job | `TestProducerConformance`, `TestProduceUnknownPlan` |
| The job record | The ID, the unit, the tool and the namespace match the change | `TestProduceUnknownPlan` |
| The plan record | Not redacted, has a readable part, not above 64 MiB | `TestProduceUnknownPlan` |
| The content | The hash of the part, the format, the limits of the reader, a time limit of one minute | `TestProduceUnknownPlan`, `TestProduceLimitsTheTime` |
| The errors | No text of the plan | `TestProduceErrorHoldsNoTextOfThePlan` |

## Contract

```go
package planfacts

func New(jobs Jobs, parts Parts, readers ...plansummary.PlanReader) (*Producer, error) // ErrMissingDependency
func (*Producer) Group() gate.Group
func (*Producer) Produce(ctx context.Context, c gate.Change, unit int, f *gate.Facts) error // ErrUnknown

package gatetest

func RunProducer(t *testing.T, p gate.Producer, known, unknown gate.Change)
```
