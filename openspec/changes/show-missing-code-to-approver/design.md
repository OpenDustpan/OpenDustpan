## Where the record comes from

The checkout of the launcher makes the list when it writes the files (`give-runner-jobs-their-code`). The step child gives it to the launcher in its result document. The launcher writes the lines of the job log from it, and sends it in `protocol.Finish`. So the log and the plan tell the same.

The result document gets the record in place of its lines of text.

## The form of a path

The step child makes one form, and the API gives it with no change:

1. A path of more than 200 bytes keeps its first and its last 100 bytes.
2. Each kept part goes through `strconv.QuoteToASCII`, without the outer quotes.
3. The characters `\...` join the two parts. No escape of Go starts with `\.`, so a cut path cannot look like a whole one.

So the text has printable ASCII only. It is always escaped, so a path with a backslash cannot look like the escape of another path. One byte gives at most 4 characters, so the text has at most 804 bytes. The encoder of the child writes `<`, `>` and `&` as 6 bytes, so a document with 50 paths has at most about 62,000 bytes. That is below its limit of 65,536 bytes, with little room: a new field of the document needs a new calculation. The body of the finish has a limit of 4 MiB.

A hostile commit can choose each path, and it cannot make the report invalid.

## The end of a phase

"A job with a commit" is a job whose `Spec.Location.Revision` is not empty.

| Phase | Report | Result |
| --- | --- | --- |
| Plan, success, with a commit | absent | The server ends the phase as failed, with the reason of the proposal, and answers 400. |
| Plan, success, with a commit | present | stored with its paths |
| Plan, success, no commit | present | 400, nothing stored |
| Each other end, no commit | present | 400, nothing stored |
| Each other end, with a commit | present or absent | the counts are stored, or no record |

An invalid report gets 400 and stores nothing. The launcher ends with the exit code for an outcome that the server does not have, and the claim lapses, as for each other refused finish.

## Layers

The launcher and its report are input from outside the process.

1. **Step child to launcher.** The child reads hostile content. The launcher checks the record of its answer with the rules of layer 3, and a bad one fails the phase before its first step.
2. **Runner API.** After it knows the phase, the handler makes a `job.MissingCode` from the body. It refuses a bad one with 400 `invalid`, and records the refusal.
3. **Domain.** `job.NewMissingCode` is the only constructor. It refuses a count below 0 or above 500,000 (the limit of files of a checkout), more than 50 entries, more entries of a kind than its count, an unknown kind, and a path that is empty, longer than 1,024 bytes or not printable ASCII.
4. **Claimer.** `job.CheckCodeReport` refuses a success with no report. The handler calls it, and the claimer calls it again, so another caller of the claimer cannot skip it.
5. **Store.** A read of the job goes through the constructor. A changed row gives the error for a damaged job, and never "complete".
6. **Use.** The CLI writes a path with `nameText`. JSON encodes it in the API.
7. **Authorization.** The counts need the right to read the job. The paths need the right to read the plan.

The audit entry of a refusal has the action `runner.finish.refused`, the namespace as its object, the job, the claim, and one of the fixed reasons `missing-code-invalid` and `missing-code-absent`. It never has a path.

## The order of the errors

1. A holder whose claim was replaced gets `ErrClaimLost`, before each check of the report.
2. The step records come next. A success that they do not support gives `ErrUnprovenSuccess`, as today, also when the report is absent.
3. Then `ErrNoCodeReport`. The handler ends the phase as failed under the same claim. When that end works, it answers 400. When it gives an error, the handler answers with that error: 409 `claim-lost` for a lost claim, and the usual answer for an error of the store, so that the launcher tries again.

## Storage

The record is part of the phase in the job row. It has no table and no column of its own. A phase from before this change has no record.

The replan of a job removes the record with the plan. The redaction of a plan does not remove it: the plan summary and the reveal answer 410, so no answer shows the paths. The job row and the backups keep them for as long as they keep the job. The job log has the same paths, and a redaction of the log does not remove them from the plan summary.

## Contract

Runner protocol, `POST /runner/v1/session/finish`:

```json
{"succeeded": true, "missingCode": {"submodules": 1, "largeFiles": 1,
  "entries": [{"kind": "submodule", "path": "modules/net"}, {"kind": "large-file", "path": "data/zones.json"}]}}
```

204 as today. 400 `invalid` for a bad or an absent report.

Package `job`:

```go
// MissingKind is "submodule" or "large-file".
type MissingKind string

type MissingEntry struct {
	Kind MissingKind
	Path string
}

// MissingCode has unexported fields. The zero value is not valid.
type MissingCode struct{ /* unexported */ }

// NewMissingCode returns ErrInvalid for a value that breaks a rule of layer 3.
func NewMissingCode(submodules, largeFiles int, entries []MissingEntry) (MissingCode, error)
func (m MissingCode) Submodules() int
func (m MissingCode) LargeFiles() int
func (m MissingCode) Entries() []MissingEntry

// ErrNoCodeReport wraps ErrInvalid. It reports a success of a plan phase of a job with a commit, with no report.
var ErrNoCodeReport error

// CheckCodeReport returns ErrNoCodeReport, ErrInvalid for a report of a job with no commit, or nil.
func CheckCodeReport(j *Job, phase int, o Outcome) error
```

`Outcome.MissingCode` and `Phase.MissingCode` are `*MissingCode`. `Claimer.Finish` can also return `ErrNoCodeReport`.

Job answer, `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`, for each phase but a deliver phase. A deliver phase runs in the server with no checkout, so it has no such field. The field is in each answer that has the phases of a job: the job, the list of jobs, and the answers to a start and to an action:

```json
"missingCode": {"status": "reported", "submodules": 1, "largeFiles": 1}
```

`status` is `reported`, `not-reported` or `no-commit`. The counts are absent when the status is not `reported`.

Plan summary, `GET .../jobs/{job_id}/plan/summary`, on each page, and the answer of `POST .../jobs/{job_id}/plan/reveal`:

```json
"missingCode": {"status": "reported", "submodules": 1, "largeFiles": 1,
  "entries": [{"kind": "submodule", "path": "modules/net"}, {"kind": "large-file", "path": "data/zones.json"}]}
```

`entries` has at most 50 items, and the counts are for the whole commit. The status codes, the actions, the paging and the ETag of the three routes stay the same.

`opendustpan job plan` prints these lines before the changes, and nothing for a report with two zero counts:

```text
The code of this plan was not complete: 1 submodule(s) and 1 Git LFS file(s) had no content.
The plan can be wrong. It can propose to delete resources that the missing code describes.
  submodule modules/net
  large-file data/zones.json
```

With more than 50, the last line is `  and 10 more`. The command writes a path with `nameText`, which puts a path with an escape or a cut in quotes and escapes it again:

```text
  submodule "a\\nb"
```

For the other statuses it prints one line: "The job had no code from Git." or "The launcher did not report if the code was complete." It prints the second line also when the answer has no `missingCode` or an unknown status. An answer with the status `reported` and an absent or negative count gives the error for an answer that the command cannot read.
