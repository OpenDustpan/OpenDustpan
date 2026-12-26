## Design

### The launcher

Before each step that changes resources, the launcher opens `errored.tfstate` in
the directory of the step. When the file exists, the launcher keeps its size and
SHA-256. After the step, it opens the file again, also when the step failed, was
stopped at its timeout, was canceled or lost its claim. A file with the same
size and hash as before is not a new one, and the launcher does nothing.

The open uses the function that opens a plan file (`openPlanFile` in
`pkg/launcher/run`). It arrives on main with the change `launcher-stored-plan`, and this
code starts after it. A link, a pipe, a directory and a file of another user are
refused. The limit is the limit of a state upload, not the limit of another reader. The launcher reads the file one
time for its hash and one time for the upload, and the proof of the request signs
the hash.

The upload runs after all processes of the step ended, and before the step end.
The finish names one of three facts:

| Fact | Meaning |
| --- | --- |
| absent | No new file. |
| `kept`, with size and SHA-256 | The server has the file. |
| `lost`, with size, SHA-256 and a fixed reason | The file is above the limit, not readable, or the server did not accept it. |

One claim has at most one file. After a step left a file, the launcher starts no later
step that changes resources, also when the step has `allowFailure`. A later apply would
start from the older state. The finish then says failed.

A launcher that dies after the step and before the upload loses the file. The outcome of
the job is then unknown, and its hold stays (ADR 439). A launcher that dies after the
upload and before the finish leaves a kept file with an unknown outcome. A person can then
store the file too.

`lost` never reads as absent. An answer that the launcher did not get is `lost`.

After a lost lease, the launcher uses the late window of ADR 439 decision 16. The
window names each route that it opens, and this upload is one of them.

### The server

The route is `PUT /runner/v1/session/unstored-state/{step}`. The server takes it
only from the session of the claim that recorded the start of the step. It seals
the bytes with an item key of the namespace, as for a plan part. One claim has at
most one file. The same bytes again change nothing, and other bytes get `conflict`.

The hold is the record that the fence of ADR 439 makes. It is not the lock of OpenTofu.
After a failed upload, OpenTofu 1.12.12 releases its lock with the HTTP backend, and it
keeps its lock with the `cloud` block. The server accepts the release by the job (ADR 439
decision 12). The change `operation-lifecycle` builds the hold. This change needs these
properties of it, and task 2.3 adds each one that is missing then:

- It starts at the recorded start of the step, so no other run fits in before the upload.
- The release of the lock by the job does not end it.
- While it stands, the server gives the lock only to the job itself.
- The audited force-unlock ends it, together with a lock that is left. It also works when
  no lock is left. Today, a force-unlock of a free workspace fails.
- A restore keeps it. The restore releases each workspace lock because a client picks
  the lock ID. That reason does not apply to a record that the server makes. A backup that
  ran during an apply then restores a held workspace, and the restore guide says so.

A result in time ends the hold only when the finish names no file and no loss, and when the
server did not refuse the last state write of the job. Else the hold stays, with the reason
`state-not-stored`. This is the same for `kept` and for `lost`.

For a job with an apply claim, the hold is the address set of the ended claim (ADR 368
decision 4). A disjoint apply starts, and the other live claims continue.

### Store the file, then release

A person does two things, in this order. Each is one action with its own rights.

1. **Store the file** (optional). `POST …/unstored-state/store` writes the kept file as the
   next version. The hold stays, so no automatic apply starts from the older state.
2. **Release the workspace.** This is the force-unlock of today, on the same routes, with the
   same rights and fence. Its audit entry also says if a kept file was stored. It also clears the address set of an ended claim that
   covers the whole workspace. Each runner job gets such a claim with a change that is not on
   main yet. Only the hold of a
   claim for a part of the state ends with the release of ADR 368 decision 4, with `unit:manage`
   and a reason. The change that builds such claims gives its route and its command.

A person who does not want the file does only step 2. The file stays readable after both.

`store` works only in one state: the job ended, its hold stands, and the hold
covers the whole workspace. An apply claim that covers the whole workspace gives such a hold too.
The hold also refuses a write without the lock, so only the job wrote to the workspace after the
recorded start of the step. The current version is then the base of the file. The server still
checks this (see "Layers").

`store` needs `unit:write` and `unit:write-forced`. The second one is necessary because the
person writes to a workspace that a job holds, with no lock of their own. The hold takes the
place of that lock: while it stands, no other caller gets the lock. So the write is no write
without the lock of ADR 44 decision 5, and it needs neither `unit:write-unlocked` nor its switch.
It still meets the `state.write` gate with the operation kind `unlocked-write`, so that a gate
that refuses such writes refuses this one too. A manual lock refuses it, as for each other state write. The other checks:

| Case | Rule |
| --- | --- |
| The file has the lineage of the current version | The server sets the serial to 1 more than the current serial. |
| There is no current version | The file becomes the first version, as it is. |
| The file has another lineage, or the current version is not the base | `409`. A person compares it by hand. |
| The content is the content of the current version, because only the answer to the last upload was lost | The server writes no version, and marks the file as stored in the current version. |
| The file is client-encrypted | The server cannot change it. It stores the bytes as they are, only with the same lineage and a higher serial, or as the first version. |
| The job had an apply claim for a part of the state | `409`. The file is a whole state, and the state can have changes of other jobs since the plan. A store would remove them. |
| The job did not end, the hold ended, or the person stored it before | `409`. |

After the release, `store` answers `409`: another run can hold the lock then, and a new serial
would make its upload fail. The person can still read the file and push it with OpenTofu.

For a job with such a claim, the person reads the file, ends the hold (ADR 368 decision 4), and
then imports the new resources. The hold refuses an import before that. In between, an automatic
apply can start from the older state. The guide says to take a manual lock first, and a test of the
guide checks that its holder can import. A merge of the kept file by instance is not part of this
change.

The job page, the workspace page, the alert and `opendustpan job unstored-state show` name the
two steps with the exact commands. OpenTofu shows none of this: it drops the text of a refusal
of its force-unlock.

```
Read it:   opendustpan job unstored-state read <namespace> <job>
Store it:  opendustpan job unstored-state store <namespace> <job>
Release:   opendustpan workspace force-unlock <namespace>/<workspace>
```

When a file waits that nobody stored, the last command of OpenDustpan says so and asks for
`--without-unstored-state`. `tofu force-unlock` cannot ask, so it releases the workspace.

While nobody stored the file, these places name it, with the job and the command that stores it:

| Place | Content |
| --- | --- |
| The hold in the workspace document, which the console shows before a force-unlock | `unstoredState` with the job, the size, the SHA-256 and `command` |
| The lock information of the HTTP backend, which OpenTofu prints when a run does not get the lock | the field `Info`: the reason of the hold, with the job and the command |
| The alert | the job and the command |
| The answer of the force-unlock, on each route that has a body | the field `warning`: `a kept state of job <job> was not stored. Read it: <command>` |
| The audit entry of the force-unlock | the change `unstoredState` with the job and the SHA-256, and `not-stored` or the ID of the stored version |

After the release, the warning names the command that reads the file, because a store is not possible
then. The `command` of a hold for a part of the state also names the read, for the same reason.

With the `cloud` block, OpenTofu 1.12.12 drops the text of a refused lock and prints its own lock
information. There, the workspace page, the alert and the CLI of OpenDustpan name the file. The
TFE-compatible answer of the force-unlock gets `"meta": {"warning": "..."}`. It must be an object:
the client of OpenTofu reads an object and ignores it, but a text there makes the command fail after the
release. An e2e test with the real CLI checks this.

These commands are new and use only the REST API. A test runs each command of the text.

The release of a client-encrypted state needs the forced-write switches of the namespace and
the unit (ADR 239 decision 4). They are off by default. This rule exists today, and this change
does not touch it. The guide says that an administrator turns them on first.

### A client-encrypted file that does not fit

When `store` refuses a client-encrypted file, the command that OpenTofu shows does not work
here. Tried with OpenTofu 1.12.12, an HTTP backend and `pbkdf2` encryption:

| Step | Result |
| --- | --- |
| `tofu state push errored.tfstate` | Fails: "This state file is encrypted and can not be read without an encryption configuration" |
| In a new directory with the `encryption` block and no backend: save the file as `terraform.tfstate`, then `tofu init` and `tofu state pull > plain.tfstate` | Gives the state in plain text |
| In the directory of the workspace: `tofu state push plain.tfstate` | Works. The backend gets an encrypted state, and `tofu plan` shows no change |

The person first releases the workspace. The lineage stays, so the push needs no `-force`. It
needs `-force` only when a newer version exists. `plain.tfstate` is a readable state with secret
values on the disk of a person. So the guide says to delete it right after the push, in the same
block of commands. The end-to-end test repeats these steps against OpenDustpan.

### A state in the output

When OpenTofu cannot write `errored.tfstate`, for example on a full disk, it prints
the state to its error output (`EmergencyDumpState`). This output goes to the job
log. The launcher masks only the secret values that it got. This behavior exists
today. This change does not fix it: the launcher cannot tell a state from other
output in a safe way, because the marker text of OpenTofu comes after the state. The
launcher reference names the risk, and issue #6105 records it.

### Layers

Each layer refuses alone.

| Hostile input | Layers |
| --- | --- |
| A link, a pipe or a file of another user | `os.Root`; the check of the step child; the check of the launcher on the descriptor |
| A file above the limit | the size check of the launcher; the limit of the route; the limit of the store |
| Another claim, an ended claim after the window, or a step that did not start | the session check; the check of the step in the service; the condition of the SQL statement |
| Other bytes than the signed hash | the proof of the request; the hash of the received bytes |
| A read with a job token | the route table; the service |
| A read or a store without the right | the route table; the service |
| A store on the job of another workspace or namespace | the job lookup in the namespace; the condition of the SQL statement |
| A `store` with a job token | the route table; the service |
| A `store` over a newer version, after the hold ended, or for a claim of a part | the service; the condition of the SQL statement |
| A name or a text of the step in a log | the file name is a constant; the reasons are constants |

## Contract

### Runner routes

`PUT /runner/v1/session/unstored-state/{step}`. Body: the bytes of the file. The proof of
the request signs their SHA-256. Answers: 204; 400 `invalid` for a step that did not start
or does not change resources; 409 `claim-lost`; 409 `conflict` for other bytes; 413
`too-large`, a new code. The limit is the effective limit of a state upload.

`POST /runner/v1/session/finish` gets one optional field:

```json
{"succeeded": false, "message": "...", "unstoredState": {"step": "apply", "result": "kept", "size": 1024, "sha256": "...", "reason": ""}}
```

`result` is `kept` or `lost`. `reason` is empty for `kept`, and one of `too-large`,
`not-readable` and `not-accepted` for `lost`. `size` and `sha256` are absent when the
launcher did not read the file. `kept` for a file that the server does not have gets 400.

### Jobs API

The base is `/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`.

| Method and path | Action on the unit of the job | Request | Answer |
| --- | --- | --- | --- |
| `GET …/unstored-state` | the actions of a full state download | none | 200 with the bytes |
| `POST …/unstored-state/store` | `unit:write` and `unit:write-forced` | none | 200 with the job |

Neither route has paging or an ETag. Error codes: 404 `job.not-found` of today, and the new
codes 404 `unstored-state.none`, 409 `unstored-state.stored`, 409 `unstored-state.not-held` (the
job runs, or the hold ended), 409 `unstored-state.claimed` (the job had an apply claim for a part of the state) and 409
`unstored-state.not-next` (the lineage, the serial or the base does not fit). A gate and a manual
lock answer as for a state write.

The job document gets the field `unstoredState`, absent when there is none: `step`,
`result`, `reason`, `size`, `sha256`, `limit` (bytes, only for `too-large`), `receivedAt` (RFC
3339), and `stored` with `version`, `by` and `at` after a store. The hold in the workspace
document has the reason `state-not-stored`, the job ID, and `unstoredState` with `job`, `size`, `sha256`
and `command`.

### Ports

In `pkg/job`:

```go
type UnstoredStates interface {
	// PutUnstoredState records a kept file, or a loss with no blob. The same
	// record again changes nothing. It returns ErrClaimLost, ErrConflict or
	// ErrNotFound.
	PutUnstoredState(ctx context.Context, claim PhaseClaim, s UnstoredState) error
	// UnstoredState returns ErrNotFound.
	UnstoredState(ctx context.Context, ns namespace.ID, job ID) (UnstoredState, error)
}
```

In the store of `pkg/workspace`:

```go
// StoreUnstoredState writes the kept file as the next version and marks the
// record as stored, in one transaction with the fence. It returns ErrNotFound,
// ErrUnstoredStored, ErrUnstoredNotHeld, ErrUnstoredClaimed, ErrUnstoredNotNext
// or namespace.ErrFenced.
StoreUnstoredState(ctx context.Context, f namespace.Fence, s StoreUnstored) (Workspace, error)
```

### Tables

`job_unstored_states`, in both dialects. The key is `(namespace_id, job_id)`, with a
foreign key to the job.

| Column | PostgreSQL | SQLite | Empty when |
| --- | --- | --- | --- |
| `namespace_id`, `job_id`, `step`, `claim_token`, `result` | `text NOT NULL` | `TEXT NOT NULL` | never |
| `reason` | `text NOT NULL` | `TEXT NOT NULL` | the file is kept |
| `item_key`, `blob_key`, `stored_md5` | `text NOT NULL` | `TEXT NOT NULL` | the file is lost |
| `sha256` | `text NOT NULL` | `TEXT NOT NULL` | the launcher did not read the file |
| `size`, `stored_size`, `stored_at_ms` | `bigint`, `NULL` | `INTEGER`, `NULL` | `NULL` when not known |
| `received_at_ms` | `bigint NOT NULL` | `INTEGER NOT NULL` | never |
| `stored_version_id`, `stored_by` | `text NOT NULL` | `TEXT NOT NULL` | nobody stored it |

The record of the hold keeps `base_state_version_id`, `text NOT NULL`, empty for a workspace with
no state. The recorded start sets it, and each state write of the job moves it.

### CLI

`opendustpan job unstored-state show|read|store` and `opendustpan workspace force-unlock`. `read`
writes the bytes to a new file with mode 0600, or to the standard output with `--output -`.

### Alternatives

- **Push the file from the launcher again.** The server refused that upload for a
  reason, for example an ended claim. A second try would hide the reason.
- **Outcome unknown.** It would hide the exit code, and decision 3 of ADR 439 keeps
  the result.
- **Push first, then release.** The hold belongs to the job, so the server refuses
  the push of the person.
- **A choice in the force-unlock.** A force-unlock with no choice then fails, and OpenTofu does
  not show the reason. The new lineage of such a release also breaks the live apply claims.
- **The lock of OpenTofu as the hold.** With the HTTP backend, the job releases it before the
  launcher sees the file.
