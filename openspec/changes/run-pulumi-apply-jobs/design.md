# Design

## 1. One preview, two parts

The step `preview` of an apply job is the step of a plan job with the flag `--save-plan=pulumi-plan.json` and the variable `PULUMI_EXPERIMENTAL=true`. It declares two outputs, each with one source: `plan-display` from the standard output of the step, and `plan-apply` from the file `pulumi-plan.json`. One run of the CLI writes both, so the two parts come from one evaluation of the program.

The structure that keeps the forms apart is the output type of run-pulumi-plan-jobs: one constructor for each source. This change adds no source. The server, the decode of the assignment and the launcher accept the pair only for the server-declared Pulumi `preview` step of an apply job. Each check refuses `plan-apply` from the standard output.

The launcher uploads `plan-apply` only after the check of the preview document passed: exit code 0 and no diagnostic with the severity `error`. A failed preview stores no part.

## 2. The steps of the apply phase

The apply phase runs on a new checkout. Its steps are `apply-install` (`pulumi install --non-interactive`) and `up` (`pulumi up --non-interactive --stack=<namespace>/<project>/<stack> --plan=pulumi-plan.json --yes --skip-preview`). Only `up` changes resources. The launcher writes the stored part `plan-apply` to the file and checks its size and its SHA-256 before `up`, as for OpenTofu.

## 3. The oldest CLI

Two layers, and each one stops an apply alone.

- **Launcher.** Before a Pulumi step that declares `plan-apply` or that changes resources, the launcher runs `pulumi version` with the environment of the step and a limit of 30 seconds. It reads one line of the form `v<major>.<minor>.<patch>` with an optional suffix. It refuses a version below 3.262.0, a version with a pre-release suffix of 3.262.0, and an output that it cannot read. It starts no process of the step. The reason of the step and the job log name the version that was found and the version that an apply needs.
- **Server.** The start of a mutating update whose context names a job reads the CLI version that the request gives (`stack.ValidCLIVersion` accepts it today and the store records it). The server refuses a version below 3.262.0 and a missing version. The refusal is in the service, before the store, and the handler writes the denial entry.

No structure removes the need for the check: the version is a fact of the machine of the runner. The guard has a removal test in each layer.

The number 3.262.0 is one constant in `pkg/stack` and one in `pkg/launcher`, because the launcher does not import `pkg/stack`. `TestApplyCLIVersionsAgree` compares them.

## 4. The state version of the plan

The plan record holds the state version of the unit that the plan phase read (`PlanRef.StateVersion`). For a stack this is the digest of the checkpoint, or the empty text for a stack with no checkpoint.

| Point | Check | Where |
| --- | --- | --- |
| Dispatch | `checkPlans` | on `main` |
| Claim of the apply phase | `checkPlans` again, in the claim transaction | `internal/store/jobstore/take.go`, the case of a stack |
| Start of the update | the service reads the job and puts the state version of its plan in the context; the store compares it with the state of the stack in the transaction of the start | `pkg/dustpan/jobclaim.go`, `pkg/stack/updates.go`, both stores |

The comparison at the start is in the transaction that allocates the version of the update. One mutating update holds a stack, so no other update can change the state between the comparison and the start.

The structure: the store reads the expected version from the context with `stack.PlanStateFrom`, as it reads the gate revision. A mutating update that names a job and carries no expected version is refused. So a new caller that starts an update for a job cannot skip the comparison.

A stale plan at the start ends the update with no change. The CLI prints the message of the server, the step `up` fails, and the job ends `failed` with the reason of the step. The job does not plan again by itself after a claim: a person starts a new job.

## 5. What the approver saw

`job.Approval` gets the field `Seen`. The approve path fills it from a port of the job service, `ServiceConfig.SeenInPlan`. The wiring gives an implementation that opens `plan-display` with the plan readers of the jobs API and lists each value of each change whose new side is unknown or masked.

- The list is sorted by address and path. The record holds the SHA-256 of the whole list, the count of unknown and of masked entries, and the first 200 entries.
- The port returns `job.ErrPlanUnreadable` when the part is missing, redacted, too large, damaged, or when a change of the summary leaves values out. The approval is then refused with 409 `job.plan-unreadable`, and the refusal has a denial entry.
- A tool with no rule (OpenTofu today) gives no record, and its approvals are as before. The decision is in the wiring, by the tool of the unit, so `pkg/job` has no case for a tool.
- The record is part of the stored job body. An old body has no field, which decodes to "no record".

The structure: `SeenProperties` has unexported fields and the constructor `NewSeenProperties`, which sorts, removes duplicates, bounds each text, and computes the digest. So a record with a digest that does not match its entries cannot exist in memory. The decode of a stored body checks the counts against the entries.

When a replan voids approvals, the store keeps the `Seen` record of each voided approval in the earlier attempt. When the new plan is stored, the reconcile asks the port for the new list and writes `ApprovalsVoided` on the plan phase: the time, and each entry of the new list that no voided approval saw, at most 200. A record that the server cannot compare (another digest with entries left out) gives the text "the server cannot compare the records".

## 6. The link

The unit state projection records the job of each final state version (`final_job`). The end of an update of a job publishes it on `main`. The job document gets the Pulumi reference next to the shared field of the resulting state version: the ID and the version of the update whose `JobID` is the job.

## 7. The start

`checkRunnerTool` accepts `apply` for a stack. It keeps the refusal of `destroy`. The missing-parts guard of the job service still decides for each job whether the server has a source and a claim check.

## Layers

| Input | Check | Test |
| --- | --- | --- |
| Server: the outputs of a step | the pair only on the server-declared `preview` of an apply job of a stack; `plan-apply` never from the standard output | `TestValidateStepsRefusesStandardOutput` (new rows) |
| Protocol: the decode of an assignment | the same, from a server with a fault | `TestAssignmentRefusesStandardOutput` (new rows) |
| Launcher: the start of a step | the same; the CLI version | `TestLauncherRefusesStandardOutput` (new rows), `TestPulumiVersionRefusals` |
| Launcher: the end of the preview | no `plan-apply` upload after a failed or unreadable preview | `TestFailedPreviewStoresNoApplyPart` |
| Server: the start of an update of a job | the CLI version, the state version of the plan | `TestJobUpdateStartRefusals`, conformance case `StartUpdate refuses another state than the plan read` |
| Server: the claim of the apply phase | the state version of the plan | `TestTakeRefusesAStalePulumiPlan` |
| Server: the approval | the readable part, whole | `TestApproveRefusesAnUnreadablePlan`, `TestSeenInPlanHostile` |
| Stored body | the counts and the entries of a record | `TestBodyRefusesDamagedBodies` (new rows) |

## Contract

```go
package stack

// MinApplyCLIVersion is the oldest Pulumi CLI version that may apply for a job.
const MinApplyCLIVersion = "3.262.0"

// ErrCLITooOld reports a start of a mutating update of a job with a Pulumi
// CLI older than MinApplyCLIVersion, or with no version. A *CLITooOldError
// names the version that was found.
var ErrCLITooOld error

// ErrPlanStale reports a start of a mutating update of a job whose plan read
// another state of the stack.
var ErrPlanStale error

// WithPlanState returns a context that carries the state version that the
// stored plan of the job read.
func WithPlanState(ctx context.Context, version string) context.Context

// PlanStateFrom returns the version of WithPlanState, and false when ctx has none.
func PlanStateFrom(ctx context.Context) (string, bool)
```

`Updates.StartBy` and `UpdateStore.StartUpdate` return `ErrPlanStale` for a mutating update that names a job, when the state version of the stack is not the version of the context, and when the context has none. `Updates.StartBy` returns `ErrCLITooOld` before it calls the store.

```go
package job

type SeenKind string

const (
	SeenUnknown SeenKind = "unknown"
	SeenMasked  SeenKind = "masked"
)

type SeenProperty struct {
	Address string
	Path    string
	Kind    SeenKind
}

// NewSeenProperties returns ErrInvalid for an entry with an empty address, a
// text above its limit or an unknown kind.
func NewSeenProperties(entries []SeenProperty) (SeenProperties, error)

func (s SeenProperties) Digest() string          // "sha256:" and 64 hex digits
func (s SeenProperties) Unknown() int
func (s SeenProperties) Masked() int
func (s SeenProperties) Entries() []SeenProperty // at most 200, sorted
func (s SeenProperties) Whole() bool             // Entries holds each entry

// NotSeenBy returns the entries of s that seen does not hold, and false when
// the two records cannot be compared.
func (s SeenProperties) NotSeenBy(seen ...SeenProperties) ([]SeenProperty, bool)

// ErrPlanUnreadable reports an approval of a plan whose unknown properties
// the server cannot read.
var ErrPlanUnreadable error
```

`ServiceConfig.SeenInPlan func(ctx context.Context, j *Job, plan *PlanRef) (*SeenProperties, error)` returns nil and no error for a unit with no rule, and `ErrPlanUnreadable` as above. `Approval.Seen *SeenProperties`. `Phase.ApprovalsVoided *ApprovalsVoided` with `At time.Time`, `NotSeen []SeenProperty` and `Comparable bool`.

API, all on existing routes:

- `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals`: new answer 409 with the existing code `job.plan-unreadable`. Action `job:approve`, as today.
- `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`: each approval gets `"seen":{"digest":"sha256:…","unknown":1,"masked":0,"whole":true,"entries":[{"address":"urn:…","path":"/inputs/prefix","kind":"unknown"}]}`, absent for an approval with no record. A plan phase gets `"approvalsVoided":{"at":"<RFC 3339 time, UTC, milliseconds>","comparable":true,"notSeen":[…]}`, absent when no approval was voided. An apply phase of a stack gets `"update":{"id":"…","version":1}` when the update exists.
- The start of an update by the Pulumi CLI: 409 with the message of `ErrPlanStale` or 400 with the message of `ErrCLITooOld`, in the error shape of the Pulumi Cloud-compatible API. Error codes `job.plan-stale` (existing) and `job.cli-too-old` (new).

Stored schema: no new table and no new column. The record is in the JSON body of the job.
