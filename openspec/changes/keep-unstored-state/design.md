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
upload and before the finish leaves a kept file with an unknown outcome. The hold then
takes the choice too.

`lost` never reads as absent. An answer that the launcher did not get is `lost`.

After a lost lease, the launcher uses the late window of ADR 439 decision 16. The
window names each route that it opens, and this upload is one of them.

### The server

The route is `PUT /runner/v1/session/unstored-state/{step}`. The server takes it
only from the session of the claim that recorded the start of the step. It seals
the bytes with an item key of the namespace, as for a plan part. One claim has at
most one file. The same bytes again change nothing, and other bytes get `conflict`.

OpenTofu releases its lock before it exits, so before the launcher can upload the file.
The server accepts that release. So the lock of OpenTofu cannot be the hold. The hold is
the record that the fence of ADR 439 makes at the recorded start of the step. This
change depends on these properties of it:

- It starts with the step and not with the finish, so no other run fits in between.
- The release of the lock by the job does not end it.
- While it stands, the server gives the lock only to the job itself.
- A restore keeps it. The restore releases each workspace lock because a client picks
  the lock ID. That reason does not apply to a record that the server makes.

The finish ends the fence only when it names no file and no loss, and when the server did
not refuse the last state write of the job. Else the hold stays, with the reason
`state-not-stored`.

For a job with an apply claim, the hold is the address set of the ended claim (ADR 368
decision 4). A disjoint apply starts, and the other live claims continue.

### The release

A hold with a kept file ends only with a choice, on the new route of the jobs API:

| Choice | Effect in one transaction |
| --- | --- |
| `store` | The next version has the content of the file, a new lineage and serial 1 more than the current serial. Then the hold ends. |
| `refuse` | The release of a force-unlock, with its fence. Then the hold ends. |

With no current version, `store` writes the first version, with a new lineage and serial 1.
`refuse` then writes no fence, as a force-unlock does today for a workspace with no state.

Each choice needs `unit:write-forced`. The choice `store` also needs `unit:write`,
because it writes a state version. For a job with an apply claim, each choice also needs
`unit:manage` and a reason (ADR 368 decision 4).

A hold with the reason `lost` has no file, so the force-unlock of today ends it.

The two force-unlock routes (`POST /api/v2/workspaces/{id}/actions/force-unlock`, and the
`UNLOCK` of the HTTP backend) get no new field. They answer `409` while a kept file waits.
A person reads this `409` in the terminal of OpenTofu, so the text has the exact commands:

```
The apply of job <job> did not store its last state. The server kept it.
Read it:           opendustpan job unstored-state read <namespace> <job>
Store it, unlock:  opendustpan job unstored-state store <namespace> <job>
Refuse it, unlock: opendustpan job unstored-state refuse <namespace> <job>
```

These commands are new and use only the REST API. A test runs each command of the text.

`tofu force-unlock` sends no choice, so it gets the `409`. A silent default would
remove the only record of the resources from the path of the person.

`store` checks that the current version is the last one that the job read or wrote.
It also checks the format, the size and the hash of the file again.

A client-encrypted file has a lineage and a serial in plain text, but the server
cannot change them inside the encrypted part. So `store` writes the file as it is,
with no new lineage. The checks of ADR 26 decision 3 apply: the same lineage and a
higher serial. The release of a client-encrypted state writes no fence today either, so
both choices need the forced-write switches of the namespace and the unit (ADR 239
decision 4). When a switch is off, the answer is 409 with the name of the switch, and
the text says that an administrator turns it on. The choice also writes the `override`
audit entry of ADR 44 decision 7.

When a check fails, `store` answers 409 and says what to do instead. The command that
OpenTofu shows does not work here. Tried with OpenTofu 1.12.12, an HTTP backend and
`pbkdf2` encryption:

| Step | Result |
| --- | --- |
| `tofu state push errored.tfstate` | Fails: "This state file is encrypted and can not be read without an encryption configuration" |
| In a new directory with the `encryption` block and no backend: save the file as `terraform.tfstate`, then `tofu init` and `tofu state pull > plain.tfstate` | Gives the state in plain text |
| In the directory of the workspace: `tofu state push plain.tfstate` | Works. The backend gets an encrypted state, and `tofu plan` shows no change |

The person first releases the lock with `refuse`. The lineage stays, so the push needs
no `-force`. It needs `-force` only when a newer version exists. `plain.tfstate`
is a readable state with secret values on the disk of a person. So the guide says to delete it
right after the push, in the same block of commands. The end-to-end test repeats
these steps against OpenDustpan.

The file stays readable after both choices, until the job goes away.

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
| A read or a choice without the right | the route table; the service |
| A choice on the job of another workspace or namespace | the job lookup in the namespace; the condition of the SQL statement |
| A `store` over a newer version | the service; the condition of the SQL statement |
| A name or a text of the step in a log | the file name is a constant; the reasons are constants |

## Contract

### Runner routes

`PUT /runner/v1/session/unstored-state/{step}`. Body: the bytes of the file. The proof of
the request signs their SHA-256. Answers: 204; 400 `invalid` for a step that did not start
or does not change resources; 409 `claim-lost`; 409 `conflict` for other bytes; 413
`too-large`. The limit is the effective limit of a state upload.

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
| `POST …/unstored-state/choice` | `unit:write-forced`; for `store` also `unit:write`; with an apply claim also `unit:manage` | `{"choice": "store", "reason": "..."}` | 200 with the job |

Neither route has paging or an ETag. Error codes, all new except the first one: 404 `job.not-found`; 404
`unstored-state.none`; 409 `unstored-state.chosen` for a second choice; 409
`unstored-state.base-changed`; 409 `unstored-state.not-next` for the lineage or the serial of a
client-encrypted file; 409 `override.off` with the name of the switch; 422 for another
`choice` or a missing reason. The two force-unlock routes answer 409 `unstored-state.waits`.

The job document gets the field `unstoredState`, absent when there is none: `step`,
`result`, `reason`, `size`, `sha256`, `receivedAt` (RFC 3339), and `choice` with `by` and `at`
after a choice. The hold in the workspace document has the reason `state-not-stored` and
the job ID.

### Port

In `pkg/job`:

```go
type UnstoredStates interface {
	// PutUnstoredState returns ErrClaimLost, ErrConflict or ErrNotFound.
	PutUnstoredState(ctx context.Context, claim PhaseClaim, s UnstoredState) error
	// UnstoredState returns ErrNotFound.
	UnstoredState(ctx context.Context, ns namespace.ID, job ID) (UnstoredState, error)
}
```

The choice writes a state version and ends the hold, so it is a method of the store of
`pkg/workspace`: `ResolveUnstoredState(ctx, namespace.Fence, UnstoredChoice) (Workspace, error)`.
It returns `ErrNotFound`, `ErrUnstoredChosen`, `ErrUnstoredBaseChanged` or `ErrFenced`.

### Tables

`job_unstored_states`, in both dialects. The key is `(namespace_id, job_id)`, with a
foreign key to the job.

| Column | PostgreSQL | SQLite |
| --- | --- | --- |
| `namespace_id`, `job_id`, `step`, `claim_token`, `result`, `reason`, `sha256`, `blob_key`, `stored_md5` | `text` | `TEXT` |
| `size`, `stored_size`, `received_at_ms`, `chosen_at_ms` | `bigint` | `INTEGER` |
| `base_version_id`, `choice`, `chosen_by` | `text`, empty for none | `TEXT`, empty for none |

`base_version_id` is the last version that the job read or wrote.

### Alternatives

- **Push the file from the launcher again.** The server refused that upload for a
  reason, for example an ended claim. A second try would hide the reason.
- **Outcome unknown.** It would hide the exit code, and decision 3 of ADR 439 keeps
  the result.
- **Push first, then release.** The hold belongs to the job, so the server refuses
  the push of the person.
- **A field in the force-unlock of the TFE-compatible API.** It would add to an API
  that we do not own, and the HTTP backend has no place for it.
- **Keep the lock of OpenTofu.** The job releases it before the launcher sees the file.
