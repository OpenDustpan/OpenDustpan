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

Each invocation and attempt has at most one file. After a step left a file, the launcher starts no later
step that changes resources, also when the step has `allowFailure`. A later apply would
start from the older state. The finish then says failed.

A crash before the finish leaves the hold. A missing upload answer
means `lost` to the launcher. Keep any durable receipt separate. Never
replace a kept file with a loss report.

### The server

Require a signed session request over TLS. Bind the proof and receipt to
the namespace, stable workspace, job, attempt, invocation, step, claim,
session and digest. Derive these identities from the recorded start.
Verify the size and digest of the bytes. Encrypt them with an item key of
the namespace. Serialize acceptance with finish, takeover and restore.
Check the namespace and restore fences at commit. A stale writer cannot
use the late window after restore.

Use the database clock and a fresh proof nonce for each retry.
After lease loss, accept only the original session through the stored
deadline of ADR 439, before the finish and without takeover. Keep that
window after release. Never extend the lease or give state write access.
Within the window an identical retry returns the original receipt status.
Different bytes conflict. Mark the first receipt late if the lease ended
or a person already released the hold. A late file serves only as evidence.
A file received before the lease ends is timely: a person may store it once
the job ends. A file received after the lease ends is late: no person can
store it, even though the server accepted it in the late window. Record the
origin, time and outcome of each request without file content.

### Hold and release

- Record the hold atomically with the changing step start. Cover the
  whole workspace unless the server proves a complete claim. In that
  case only disjoint applies may proceed.
- Require a timely authenticated end of each changing step and server
  evidence of its durable final save before automatic clearance. Bind the
  final save to that attempt and invocation. An intermediate write, a
  missing file or an exit code cannot prove it. Record refusals even
  when the launcher reports nothing. Keep the outcome separate.
- Keep the hold on lease loss, unknown end, refused or missing final save,
  or a kept or lost file. A refresh cannot clear it. A job can release
  its tool lock without releasing the hold. Show “Tool lock released.
  Workspace still held.” in that case.
- Preserve unresolved holds, evidence and releases over restore. Merge by
  stable identity. An older backup cannot undo a release. Retain the
  encrypted original and its key until reconciliation and through state
  retention. Warn before expiry. Prevent deletion under a hold even if
  the job or its logs expire.
- Show “Final state missing. Further writes are blocked.” for a missing
  save. Show authorized operators the affected jobs, attempt, invocation,
  scope, last durable version, file status and expiry. The workspace,
  job, alert and HTTP lock information name the next command. The cloud
  client can discard lock text, so keep the API and CLI guidance.
- Compare the original with the durable state and real resources.
  Reconcile real resources explicitly even without a file. Record that
  reconciliation in the release reason. If imports must follow release,
  take a manual lock before release and keep it through verification.
  Never overwrite a disjoint change with a whole file.

A person may first use `store` once for a timely file after the job ends.
In one transaction require the original whole-workspace hold, current
namespace and restore fences, no competing writer, a parent equal to the
hold's `base_state_version_id` (the recorded start version, moved by each
state write of the job), and an exact receipt match. Require
`unit:write` and `unit:write-forced`. Check the manual lock and the
`state.write` gate with kind `unlocked-write`. Refuse a stale parent,
partial claim, late receipt or released hold with 409. Validate the state
as on upload. Keep the exact bytes and serial, including valid jumps.
Require the same lineage and a higher serial unless this is the first
version. If the bytes already match the current version, record its ID
without a second write. Audit the actor, job, attempt, digest, size and
version. Never clear the hold here.

Use the release operation of `change-hold` after reconciliation.
Require a person with `unit:write-forced`, the exact current job set,
a reason and no live competing writer. Check again in the transaction.
Audit success and denial, including the jobs and file disposition.
A whole-workspace release writes a new lineage in the transaction.
If client encryption prevents that fence, refuse release. A switch
that allows a tool lock override cannot waive the fence. Never
send a key to the server. An ordinary `tofu force-unlock` cannot
supply the release conditions. Show the remaining hold.

### ADR check

ADR 481 changes ADR 439 decisions 1 and 16, ADR 133 decision 11 and
ADR 368 decision 4. It extends ADR 26 decision 3. See the proposal for
the decision text and change chains. Preserve ADR 478 for serial gaps.
ADR 240 governs each reveal. ADR 250 governs the layers below.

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

`PUT /runner/v1/session/unstored-state/{step}`. Body: the bytes of the file. The session proof signs the identity above and the SHA-256. Answers: 204 for a timely or late file, and for an identical retry (with the
original receipt); 400 `invalid` for a step that did not start or does not
change resources; 409 `claim-lost` for another session, attempt, invocation,
claim or step; 409 `window-closed` when a finish, takeover, restore fence or
the stored deadline precedes the upload; 409 `conflict` for other bytes; 413
`too-large`, a new code. The limit is the effective limit of a state upload.

`POST /runner/v1/session/finish` gets one optional field:

```json
{"succeeded": false, "message": "...", "unstoredState": {"step": "apply", "result": "kept", "size": 1024, "sha256": "...", "reason": ""}}
```

`result` is `kept` or `lost`. `reason` is empty for `kept`, and one of `too-large`,
`not-readable` and `not-accepted` for `lost`. `size` and `sha256` are absent when the
launcher did not read the file. `kept` for a file that the server does not have gets 400.

### Jobs API

The base is `/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/attempts/{attempt}/invocations/{invocation}`.
Check the stable workspace of that job. Require a person on both routes.
A download needs `unit:read` and `unit:read-secrets`. Audit each reveal and
denial. A store request names the reviewed digest and expected version.

| Method and path | Action on the unit of the job | Request | Answer |
| --- | --- | --- | --- |
| `GET …/unstored-state` | the actions of a full state download | none | 200 with the bytes |
| `POST …/unstored-state/store` | `unit:write` and `unit:write-forced` | `{"sha256":"...", "version":"..."}` | 200 with the job |

Neither route has paging or an ETag. Error codes: 404 `job.not-found` of today, and the new
codes 404 `unstored-state.none`, 409 `unstored-state.late`, 409 `unstored-state.stored`, 409 `unstored-state.not-held` (the
job runs, or the hold ended), 409 `unstored-state.claimed` (the job had an apply claim for a part of the state) and 409
`unstored-state.not-next` (the lineage, the serial or the base does not fit). A gate and a manual
lock answer as for a state write.

The job exposes `unstoredState` for each invocation, with `attempt`,
`invocation`, `step`, `result`, `reason`, `scope`, `lastDurableVersion`, `size`,
`sha256`, `limit` in bytes, `late`, `receivedAt` and optional `expiresAt` in
RFC 3339. `scope` is `whole-workspace` or the complete claim address set that
narrowed the hold. After a store, `stored` names the version, person and time
in RFC 3339. The workspace reports `state-not-stored` separately from the tool
lock.

`GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/change-hold`
returns the current hold, its scope and the exact set of affected jobs with
their attempt and step. A person uses that set for release and the CLI prints
it for confirmation. Use
`POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/change-hold/release`
with `{"jobs":["..."],"reason":"..."}` under the contract of `change-hold`.
A stale set, competing writer or missing fence gives 409. Success gives 204.

### Ports

In `pkg/job`:

```go
type UnstoredStates interface {
	// PutUnstoredState records a kept file, or a loss with no blob. The same
	// record again returns nil and changes nothing, inside the open window. It
	// returns ErrClaimLost, ErrConflict, ErrWindowClosed, namespace.ErrFenced or
	// ErrNotFound. ErrWindowClosed means a finish, takeover, restore fence or the
	// stored deadline precedes the upload, including an identical retry; the
	// stored timing never changes on a retry.
	PutUnstoredState(ctx context.Context, f namespace.Fence, claim PhaseClaim, s UnstoredState) error
	// UnstoredState returns ErrNotFound.
	UnstoredState(ctx context.Context, ns namespace.ID, job ID, attempt, invocation string) (UnstoredState, error)
}
```

In the store of `pkg/workspace`:

```go
// StoreUnstoredState writes the kept file as the next version and marks the
// record as stored, in one transaction with the fence. It returns ErrNotFound,
// ErrUnstoredLate, ErrUnstoredStored, ErrUnstoredNotHeld, ErrUnstoredClaimed, ErrUnstoredNotNext
// or namespace.ErrFenced.
StoreUnstoredState(ctx context.Context, f namespace.Fence, s StoreUnstored) (Workspace, error)
```

`StoreUnstored` names the workspace fence, the expected parent state version
(the hold's `base_state_version_id`), the reviewed digest and expected serial
jump. The store locks the hold row and compares the expected parent with
`base_state_version_id`. The transaction that records each state write of the
job moves `base_state_version_id` to the new version, so the next store or
apply of that job compares against the latest version it wrote.

### Tables

`job_unstored_states`, in both dialects. The primary key is
`(namespace_id, job_id, attempt_id, invocation_id)`, so one invocation and
attempt has at most one file. The `step` column must equal the changing step
recorded for that invocation; an upload naming another step gets 400 `invalid`.
Preserve the identity independently of job cleanup. Index `expires_at_ms` for
retention. The `timing` column holds `timely` or `late`: `late` maps to the
boolean `late` in the API, and `timely` maps to `false`. The first receipt sets
it and no retry changes it.

| Column | PostgreSQL | SQLite | Empty when |
| --- | --- | --- | --- |
| `namespace_id`, `job_id`, `attempt_id`, `invocation_id`, `workspace_id`, `session_id`, `step`, `claim_id`, `timing`, `result` | `text NOT NULL` | `TEXT NOT NULL` | never |
| `reason` | `text NOT NULL` | `TEXT NOT NULL` | the file is kept |
| `item_key`, `blob_key`, `stored_md5` | `text NOT NULL` | `TEXT NOT NULL` | the file is lost |
| `sha256` | `text NOT NULL` | `TEXT NOT NULL` | the launcher did not read the file |
| `size`, `stored_size`, `stored_at_ms`, `expires_at_ms`, `reconciled_at_ms` | `bigint`, `NULL` | `INTEGER`, `NULL` | `NULL` when not known |
| `received_at_ms` | `bigint NOT NULL` | `INTEGER NOT NULL` | never |
| `stored_version_id`, `stored_by` | `text NOT NULL` | `TEXT NOT NULL` | nobody stored it |

The record of the hold keeps `base_state_version_id`, `text NOT NULL`, empty for a workspace with
no state. The recorded start sets it, and each state write of the job moves it,
so it is the parent that the store requires.

### CLI

`opendustpan job unstored-state show|read|store <namespace> <job> --attempt <attempt> --invocation <invocation>`
selects one receipt. The store command confirms the digest and version.
The read command creates a new file with mode 0600.
`opendustpan units release-hold --namespace NAME UNIT_ID --reason TEXT`
shows the affected jobs and confirms the current set before submission.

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
