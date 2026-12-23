# Design

## One place for the decision

The package `internal/api/holdername` decides who sees the name of a principal. An
adapter puts the caller into the context of the request after it knows the
principal. Each writer of a name asks the package.

The package hides the name when the context has no caller. So a route that forgets
the caller hides a name from a person, and a test of that person fails. It never
shows a name to a job.

A principal with only one mark of a job token, the job ID or the kind of the
credential, sees no name.

## What the answer has in place of the name

| Object | Name in the answer to a job token |
| --- | --- |
| A lock, a state version, an update, a claim of a job | The ID of that job |
| The same object of a person | `another-principal` |
| A manual lock | `another-principal`. The time and the reason stay |
| The state of a stack at a time | `another-principal` |

The reason of a lock is text that a person wrote. It stays, because it says why the
run stops.

## The fields and texts

| API | Fields and texts |
| --- | --- |
| TFE-compatible | `lock-holder`, `holder`, `fence-by`, `requested-by`, the text `is locked by User`, the text and the arguments of a manual lock |
| HTTP backend | `Who` and `Info` of the lock info |
| Pulumi Cloud-compatible | `requestedBy` of an update and of the state at a time, the text and the arguments of a manual lock |
| Claims | `principal` |

OpenTofu reads only the start of the text `is locked by User`, so it still knows that
the workspace is locked. Neither CLI reads the other fields.

## Layers and hostile tests

| Layer | Attack | Test |
| --- | --- | --- |
| The decision | One mark of a job token, no caller, the starter of the job | `TestNameOfAPrincipal`, `TestManualKeepsTheRefusal` |
| The routes of the CLIs, through the complete server | Each request that names a holder, in each phase | `TestJobTokenReadsNoNameOfAPerson`, `TestJobTokenStartMeetsAManualLockWithNoName` |
| The lock of another job | The answer names the starter of that job | `TestJobTokenSeesTheJobOfALock` |
| The claims | A claim of a person and of a job | `TestClaimListNamesNoPersonToAJob` |
| The real CLI | The error text of OpenTofu under the lock of a person | `TestJobTokenRunsOpenTofu` |
