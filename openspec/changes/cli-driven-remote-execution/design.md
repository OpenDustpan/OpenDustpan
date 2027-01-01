## Context

The OpenTofu cloud block drives runs through the TFE-compatible API. ADR 254 ships speculative plans on runners. ADR 452 decides the apply, and the change `opentofu-remote-apply` builds it after this one.

## Decisions

1. **Keep slice 1 unchanged.** Upload a configuration version as a file set with archive checks. Start a plan job with source kind cli and only the fixed arguments refresh, refresh-only, target-addrs, replace-addrs and is-destroy. Seal run variables. Read the log through a signed URL. Answer poll routes without 404. Refuse every apply route. The adapter check runs before a run exists. The gate check runs after, so the run ends as errored.
2. **The apply is in another change.** ADR 452 decides the apply, the stored plan, `-auto-approve`, the saved plan of `-out` and the `remote` backend. The change `opentofu-remote-apply` builds them. Cancel of a plan cancels its job. Masking covers the exact value across chunk bounds. Derived values stay a documented limit. The CLI keeps one log URL for a phase and never asks for a new one. So a rotation of the signing key keeps the old key for checks until the last URL of that key ends. The token has a format prefix and the ID of the key version, as the signed plugin URL has, so the server knows the key. The route answers with `Cache-Control: no-store` and `Referrer-Policy: no-referrer`.

## Structure

Unexported type remotePlan with constructor newRemotePlan that checks the workspace execution mode, the speculative flag, the allowlisted arguments and the pool before it makes a job spec, so no caller builds a remote plan without the checks.

## Risks

- A secret run variable leaks into a log, an audit entry or an answer.
- Masking covers only the exact value; a value derived from a secret is not masked.
- The CLI polls a route that answers 404 and stops.
- A signed log URL replays for another job or principal.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| TFE adapter | Allows only speculative uploads on agent workspaces with allowlisted arguments and refuses every apply route. | Send speculative=false, an unknown argument, a bad archive and actions/apply directly to the adapter. |
| job service | Checks the run action on the unit and the change.propose gates before the plan job starts. | Start a plan without the grant and with a gate refusal; no job starts. |
| HTTP handler | Binds the log URL to one job, phase and principal, checks the read action at mint and at read, and masks values. | Replay the URL for another job or after expiry; send a secret split across chunks. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant C as tofu CLI
participant A as TFE adapter
participant S as job service
participant R as runner
C->>A: upload configuration version
A->>S: start plan job
S->>R: claim plan phase
C->>A: poll run and read log-read-url
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
T[internal/api/tfe] --> W[pkg/workspace]
T --> N[internal/remoterun]
N --> W
T --> J[pkg/job]
R[internal/api/runnerapi] --> J
R --> F[internal/source/fileset]
T --> F
C[cmd/dustpan-launcher] --> L[pkg/launcher/run]
C --> F
```

States on main in the touched packages:

```mermaid
stateDiagram-v2
online
offline
draining
must_rejoin
retired
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> planning
planning --> planned
planning --> errored
planned --> [*]
errored --> [*]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| signed log URL lifetime | 15 minutes past phase end | minutes | one plan phase read |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph CLI[CLI trust zone]
C[tofu CLI]
end
subgraph SRV[Server trust zone]
A[TFE adapter]
S[job service]
L[signed log read]
end
subgraph RUN[Runner trust zone]
R[runner and launcher]
end
C --> A
A --> S
S --> R
C --> L
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | boundary check | Adapter accepts only speculative uploads and allowlisted arguments. | Send a bad archive and an unknown argument. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | encode or contain | Variables are sealed in the job spec and masked in the log. | Send a secret variable and check log, audit entry and answer. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | limit | Log URL is bound to one job, phase and principal with a short expiry. | Replay the URL after expiry. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | authorize at point of use | Handler checks the log read grant at mint and at read. | Remove the grant after mint and read. |
| CLI to server | I | A secret run variable leaks into a log, an audit entry or an answer, or a log URL replays for another job. | fail closed | Expired or unbound reads fail with no partial secret. | Read for another principal. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Configuration version upload | Upload or archive check fails | The CLI stops with the JSON:API error; no job starts | no run, no job |
| Gate and authorization check | Gate refusal or missing grant after the run exists | No retry | run errored, job not claimed |
| Signed log read | The log URL ends at its limit, or the principal lost `job:read-logs` | None. The CLI stops with an error | the job continues, and the console and the API show its log |

## The parts that main does not have

### The file set of an upload

`internal/source/fileset` holds the format of ADR 199 decision 3 with the exact form of RFC 74 section 3. It imports the standard library and `internal/jcs`, the RFC 8785 writer that moves out of `internal/selfservice` (ADR 199 decision 10). It is in `internal/`, because no SDK type reaches it (ADR 272 decision 4). `pkg/launcher` never imports `internal/`. So `pkg/launcher/run` declares a port with one method, which checks and unpacks a file set into an empty directory, and `cmd/dustpan-launcher` gives it the implementation.

- `Convert` reads the tar.gz of the CLI one time and writes the canonical tar file. It accepts regular files, directories and symbolic links. It drops the directory entries, because a file set has none. Every other entry refuses the archive. It never repairs a path, a target or a duplicate name.
- The mode of a file becomes `executable` when the owner may execute it, else `file`. A file set has no other mode.
- `Read` checks a manifest against its digest. `Unpack` parses no header. It makes each header from the manifest and compares the bytes, checks the hash of each file, and writes through an `os.Root` into an empty directory.
- An empty directory of the configuration is not in the checkout. The docs page says so.
- The limits are those of RFC 74 section 6: 10,000 entries, 64 MiB of content, 16 MiB for one file and 4 MiB for the manifest. The gzip stream has a limit of its own, so a small archive cannot become a large one.

### The run and its configuration version

Two tables in the baseline of both dialects, in the domain package `workspace`, because no other tool has them. Each row names the workspace by its stable ID.

- `configuration_versions`: the ID `cv-`, the workspace, the creator, `speculative`, the state (`pending`, `uploaded`, `errored`), the hash of the upload token and its expiry, `body_mac` for the uploaded body, and the digest of the file set. The manifest and the keys are only in the record of the file set, so one redaction reaches each copy.
- `remote_runs`: the ID `run-` and the ID of the job without its prefix, the workspace, the configuration version, the principal, the message, and the reason of a run that has no job. The run and its configuration version name the same workspace, and the store checks this in the insert.

The create of a version, an accepted upload and the create of a run write no audit entry, as the create of a pending state version writes none. The rows hold who made them and when. The entry of the start of the job covers a run that has a job, and `EndRemoteRun` writes the entry of a run that has none. A refused upload writes a denial entry.

The server makes the ID of the job before the start and stores the run first. `StartRequest` gets the field `ID`, which no API sets. So a crash between the two writes leaves a run with no job. A read of such a run answers `errored` after 1 minute, and never `pending` with no end. The read that finds it stores the end of the run, and the start of a job checks that the run did not end. Each of the two checks is in the transaction of its write, under the lock of the namespace: the end refuses a run whose job exists, and the insert of the job refuses a run that ended. So a slow start never shows `errored` and then `pending`.

### The upload

The `upload-url` has the capability token of `ScopeUpload`, as the state upload has. The token is random and ends after 15 minutes. The server stores only its hash. The first upload that ends its checks takes the version. After that, the same token with the same bytes answers 200 and changes nothing, because go-tfe can send a request again after a lost answer. The same token with other bytes gets 403. Of two uploads at the same time, the fenced update from `pending` lets one win, and the other is compared with it. For that compare, the version keeps `body_mac`, the HMAC-SHA256 of the SHA-256 of the body. Its key is the upload token, which the server does not store. So `body_mac` does not tell whether a guess of the content is right. The digest of the file set in the same row can tell it: it is a hash with no key of the paths, modes, sizes and hashes of the files. A person who has a copy of the database, and who knows all the content but one small value, can test guesses of that value. RFC 74 section 7 keeps this digest and names the cost of a hash of the plaintext. The compare takes constant time. The handler takes a slot of the body gate, converts the body to a spool file, stores the file set (see "The record of a file set"), and then sets the version to `uploaded` with the digest. These are separate fenced transactions, and each step is idempotent: the client sends the same bytes again after a failure, and the server continues from the stored record. A file set that no version names expires like an upload that no run uses. A failure sets `errored`, only from `pending`, with a reason that names the entry by its number and not by its text.

### The record of a file set

ADR 199 decisions 5, 8 and 9 give the rules. The table `file_sets` is tool-neutral. Its port is in `internal/filesets`, because the SDK does not need it yet, and OpenTofu is its first user.

- The key is the namespace, the unit (its stable ID) and the digest. The record holds the sealed manifest, the blob key, the item key and the sizes of the tar file. `configuration_versions` holds the digest only.
- The server writes a file set in three steps. It prepares the wrapped item key before opening the transaction and stores the key record and the file set record together, then the sealed tar file under a name of its own, and then the name in the record. The first name stays: a second writer deletes its own file. A record without a tar file reads as missing. So no record names a file that is not there, and a restore of a backup never waits for one.
- The seal of the tar file is bound to its blob key, and the item key is bound to the unit and the digest. The seal of the manifest uses the data key of the unit and is bound to the tool and the digest.
- The item ID in the history is the hex part of the digest, because an item ID has no colon.
- The blobs are in `file-sets/<tool>/<unit ID>/<hash>/`, apart from the state blobs of the unit, because the sweep of the state blobs deletes each file that no state version names. The purge of a unit deletes both directories.
- The producer in the manifest is `tfe.upload`, with the ID of the configuration version as its version. So each upload is a file set of its own (lead, 2026-12-22). This differs from RFC 74 section 8, where equal content has an equal digest and the server refuses it after a redaction. The reason: an unchanged configuration must still get a plan after the retention period. The first cost: two uploads of equal content are stored two times. The second cost: a redaction does not stop a later upload of the same files.
- The SHA-256 of the tar file stays inside the sealed manifest. The record has no plain copy of the tar hash, and neither does a backup. The separate manifest digest can reveal a short secret to a reader of a database copy until the upload includes a value derived from its token. Keep the route disabled until `upload-digest-confirms-no-guess` protects that digest. A redaction keeps the manifest (ADR 199). A person who can read the manifest can still compare a guess with its hashes. The docs page tells the reader to change a leaked secret even after a redaction.
- Equal content has an equal SHA-256 of the tar file. A redaction of one file set opens the manifests of the unit, and answers with the list of the other file sets that have the same SHA-256 and are not redacted. The storage limit of the workspace bounds this read. With `sameContent` `true`, it redacts all of them, with one history redaction and one audit entry for each. So a person who removes a leaked secret sees each copy. The comparison is of the whole tar file. The docs page says that a copy in an upload with other changes is not in the list.
- The backend method `RedactAndListCopies` first redacts one file set. It then reads the retained manifest and one committed, unredacted record at a time in item order. The scan excludes a file set if its row has a redaction mark or the redaction log names the item. The caller must authorize the unit before the call. The vault checks the unit before it opens each manifest. It returns separate lists for matches and for manifests that it cannot read. If it cannot read the target manifest, it names the target and makes no comparison. A store error during the scan returns the completed redaction and an error. The scan does not hold a snapshot across reads. A concurrent upload can be absent from the result. The route and the option to redact all copies are still pending.
- The stored tar files and manifests of one workspace have a limit of 1 GiB in total, an installation setting with its effective value in the API. Main has a limit for pending state versions only. The count holds the bytes that are in the store: a redacted upload counts until its tar file is deleted. The API also shows the bytes in use. When an upload would pass the limit, the server makes room in the transaction of the insert: it redacts the oldest uploads that a run used, when each run of the upload ended and none had an apply phase. Each of these redactions is by a housekeeping principal with a stored grant, with the cause `storage-limit` and has one audit entry. It never redacts an upload with a run that is open, that waits or that applied, or an upload that no run used yet. It redacts nothing when all of these uploads together do not make enough room. Only then the upload gets 422 `source.storage-full`, with the limit, the size in use and the way out: redact old uploads. At most 10 configuration versions of a workspace are `pending`, as for state versions.
- Each pool has the five limits of RFC 74 section 6, with the defaults of that section. The upload uses the limits of the pool in the unit settings. With no choice there, it uses the lowest value of each limit over the pools for jobs of the namespace. The launcher uses the limits in its assignment. The API shows the effective values.
- A file set is a history item of the kind `file-set`. Its expiry, its redaction and its purge are those of RFC 74 section 8. An upload that no run uses expires 24 hours after the upload, as a redaction by the housekeeping principal `history-retention`, with the cause `retention` and an audit entry.

### The source and the variables of a job

- `job.Spec` gets `FileSet`, the digest, and `Variables`, the names of the run variables. A spec has a `Location` or a `FileSet`, never both. The unexported constructor of the pair checks this.
- The values are in one sealed blob with its own item key. The server deletes the blob and the key in the transaction that ends the job (ADR 310 decision 3: "sealed for the run only"). The spec, the job document, the audit entries and the start hash hold the names only.
- The session gets `GET /runner/v1/session/files/manifest`, `GET /runner/v1/session/files/tar` and `GET /runner/v1/session/variables`. No request names a file set or a job: the server reads both from the claim. The `Assignment` gets `fileSet` (the digest, the sizes) and `variables` (true or false), with a new assignment version. A runner with an older launcher does not get the claim.
- The launcher checks the manifest against the digest, and then the SHA-256 of the whole tar file. It unpacks into a staging directory as the step user, and moves the tree to the work directory in one step (ADR 199 decision 7). It writes the variables to a file in the directory of the step, on the memory volume, with mode 0600, and adds `-var-file=` with its path to the plan step. The file goes away after the step.
- Each step of the job gets `TF_FORCE_LOCAL_BACKEND=1`. With it, the `cloud` block uses the server for the state only. Without it, the plan step starts a second remote run.

### Masking

The CLI sends each value as an HCL expression, so the text `"s3cr3t"` arrives with its quotes. The launcher adds the expression, and each string in it, to the masker of each step. It also adds the forms in which OpenTofu prints a string: with escapes, as JSON, each line of a string with more than one line, and each string in a string that is JSON. The masker does not hide a value shorter than 4 bytes (`launcher.MinMaskLen`), because it would hide common text. So the requirement "Variables stay secret" holds for a string of 4 bytes or more. The docs page gives this limit, and names the environment and the profile of the runner as the place for a short secret. Numbers and booleans are not masked.

A masker holds at most 4096 values of at most 64 KiB (`launcher.MaxMaskValues`, `launcher.MaxMaskLen`), and a step fails above that. So `POST /runs` counts each value that the launcher adds to the masker, the expression and each string in it, and answers 422 with the limit and the count, and never with a value. The credentials of the step need places too, so the limit for the variables is 3840 values. `launcher.NewRunVariables` makes the same check on the server and in the launcher.

### The log of a phase that did not run

The CLI prints the reason of a run only when it is in a log. It shows an error of its own when the log URL is empty. So the server makes the log of a phase that ended before a runner had it: a refusal by a gate, a pool that went away, a cancel in the queue.

- The run has the ID of its job before the start, so the log URL has the same form. The handler finds the run by that ID. The object of `job:read-logs` is the workspace of the run, also when the job does not exist.
- The log is the reason of the run, from a fixed list of texts with their args. It has the STX and ETX marks that go-tfe looks for. It holds no value of a variable.
- The status of the plan is `errored`, `canceled` or `unreachable`. go-tfe stops the read of a log only at such a status.

## Contract

```go
package fileset

type Limits struct {
	Manifest, Content, File int64
	Entries                 int
}

func DefaultLimits() Limits

// Spool holds the content of the files while Convert sorts them.
type Spool interface {
	io.Writer
	io.ReaderAt
}

// Convert writes the canonical tar file of the gzip tar archive r to w.
func Convert(r io.Reader, spool Spool, w io.Writer, p Producer, l Limits) (*Set, error)

// Read returns the file set whose manifest has the digest digest.
func Read(manifest []byte, digest string, l Limits) (*Set, error)

// Unpack writes the entries of s, read from the canonical tar file r, to root.
func (s *Set) Unpack(r io.Reader, root *os.Root) error
```

`Convert` returns `ErrArchive` for an archive that it refuses and `ErrLimit` for a limit. `Read` and `Unpack` return `ErrCorrupt` for a file set that does not match its digest or its manifest. An error of `r`, `spool`, `w` or `root` keeps its own cause and matches none of the three.

| Route | Action or credential | Success |
| --- | --- | --- |
| `POST /api/v2/workspaces/{workspace_id}/configuration-versions` | `unit:run-plan` | 201 |
| `PUT /api/v2/configuration-versions/{cv_id}/upload/{token}` | the token | 200 |
| `GET /api/v2/configuration-versions/{cv_id}` | `unit:run-plan` | 200 |
| `POST /api/v2/runs` | `unit:run-plan`, on the workspace of the run and of its configuration version | 201 |
| `GET /api/v2/runs/{run_id}` | `job:read` | 200 |
| `GET /api/v2/runs/{run_id}/run-events` | `job:read` | 200, an empty list |
| `POST /api/v2/runs/{run_id}/actions/cancel` | `job:cancel` | 202 |
| `POST /api/v2/runs/{run_id}/actions/apply` and `/discard` | `job:read` | none, the refusal of ADR 254 decision 7 |
| `GET /api/v2/plans/{plan_id}` | `job:read`, and `job:read-logs` for `log-read-url` | 200 |
| `GET /api/v2/logs/{job_id}/{phase}/{token}` | the token, then `job:read-logs` of the principal in it | 200 |
| `GET /api/v2/organizations/{organization}/runs/queue` and `/capacity` | `namespace:read`, jobs filtered by `job:read` | 200 |
| `GET /api/v2/workspaces/{workspace_id}/runs` | `unit:read`, runs filtered by `job:read` | 200 |
| `PATCH /api/v2/workspaces/{workspace_id}` and the route by name, with `execution-mode` and `agent-pool-id` | `unit:manage` | 200 |

A job token gets 403 on each route that writes: a configuration version, a run, a cancel, an apply, a discard, `execution-mode` and `agent-pool-id`. The adapter and the service each check this.

`agent-pool-id` is the ID of the runner pool of the unit settings (ADR 452 decision 7). The unit settings are its one home: a write has the authorization, the version check, the checks of the pool and the form of the audit entry of the tool-neutral settings route, and a read answers the ID from there. That is the effective pool: the pool that the unit names, or the default of the namespace. So a person sees where the jobs go. The unit settings are also where "the workspace names" its pool, as ADR 254 decision 4 says: each other job of the unit uses the same pool. A pool of another namespace, a pool that takes no jobs and an unknown pool get the same 422, `unit-settings.pool-unknown`.

The fields that the CLI reads before it starts a run:

| Field | Value |
| --- | --- |
| `operations` in `entitlement-set` | true when the namespace has a pool with the purpose `jobs` (ADR 254 decision 2) |
| `can-queue-run` of an `agent` workspace | `unit:run-plan`. A `local` workspace keeps `unit:write` |
| `can-queue-apply` of an `agent` workspace | `unit:run-apply` or `unit:run-destroy`. The start of the run checks the action of its operation. Without both the CLI refuses `tofu apply` with its own text |
| `has-changes` of a run | true after a plan that ended, until a plan reports that it has no change |

### The write of `execution-mode` and `agent-pool-id`

A person sets these fields with the API. The `tfe` provider does not work with OpenDustpan yet: it asks service discovery for `tfe.v2.2`, which the server does not advertise. ADR 273 leaves that service to the slice that serves `tfe_outputs`, and this change does not add it. But the answers here fit the requests of the resource `tfe_workspace_settings`, so that the later slice does not have to change them. These facts come from the source of `terraform-provider-tfe` v0.84.0 and `go-tfe` v1.112.0:

- `tfe_workspace_settings` sends `PATCH /api/v2/workspaces/{workspace_id}`. It writes the pool as the attribute `agent-pool-id`. It reads the pool from the relationship `agent-pool`, with the type `agent-pools`. So a read answers the ID in both places, with no name and no link of the pool.
- With a mode in its configuration, it sends the mode, the pool and `setting-overwrites` with `true`. The pool is an empty text when the mode is not `agent`.
- It always sends `global-remote-state`, `project-remote-state`, `assessments-enabled` and `auto-apply`. The value is the one that it read, or `false`.
- With `tags = {}`, it first sends a `PATCH` that has only the relationship `tag-bindings` with an empty list.
- With no mode in its configuration, and when a person destroys the resource, it sends `execution-mode` `remote`. `setting-overwrites` is `false` on a create and a destroy, and `true` on an update. This asks for a default of an organization, which OpenDustpan does not have.

The server answers a `PATCH` with this table:

| Request | Answer |
| --- | --- |
| `agent`, with or without the ID of a pool | The mode is `agent`, and a pool in the request goes to the unit settings. With no pool for jobs in the namespace, 409 `runner.pool-required` |
| `local`, with no pool or an empty pool | The mode is `local`. The pool of the unit settings stays, because the other jobs of the unit use it. This write is also possible with no pool in the namespace, so it is the way out |
| The ID of a pool with no mode | The pool goes to the unit settings, and the mode stays |
| `local` with the ID of a pool | 422. The two fields contradict each other |
| An empty pool with no mode or with `agent` | 422. The tool-neutral settings route removes the choice of a pool |
| `remote`, another mode, `null`, or the old field `operations` | 422 with the name of the field. The text says to name `agent` or `local` |
| `setting-overwrites` that has only `execution-mode` and `agent-pool`, each `true` | The field changes nothing. A read does not answer it |
| `setting-overwrites` with `false`, with another key or with another type | 422 with the name of the field |
| Another field that has the value of a read before the write | The field changes nothing. A field that no read answers counts as `false`, an empty text or an empty list, as `go-tfe` reads it. This holds only for the names in the update options of `go-tfe`. Each other name gets 422 |
| Another field with another value | 422 with the name of the field. The server never ignores a setting that it does not have |
| The relationship `tag-bindings` with an empty list | It changes nothing. A list with a tag and each other relationship get 422 with the name of the relationship |

- **All or nothing.** The server checks the whole request first. One NEW store method then changes the mode and the pool in one fenced transaction. It is in the port of `pkg/workspace`, with its conformance cases there, because only OpenTofu has a mode. The adapter of the store writes the record of the unit settings with the same internal function as the present `Put`. The method takes the lock of the namespace that the removal of a pool takes, and checks the pools again under that lock. It takes the mode, the ID of the pool and the version of the unit settings that the service read, as plain values, and returns sentinels of `pkg/workspace`. So `pkg/workspace` does not import `pkg/unitsettings`, which would be an import cycle. The adapter reads the record in the transaction and changes only its pool. Another version gives 409 with the NEW code `unit-settings.changed` and changes nothing.
- **One check of the pool for each writer.** The present `Put` of the unit settings gets one more check. When a write sets another pool that is not empty, it checks in its own transaction, under the lock of the namespace, that the pool exists and takes jobs. A write that removes the choice, or that keeps the same pool, does not run this check. The write of the default pool of the namespace gets the same check. It is the same for each unit, so the tool-neutral code knows no mode of a tool. The contract of the port changes: a refusal is a NEW sentinel `unitsettings.ErrPoolUnknown`, and the routes answer it with 422 `unit-settings.pool-unknown`, as for the first check. The store still does not check the connection.
- **The way out reads no settings.** A request with no pool does not read, check or change the unit settings. So `local` also works when they name a pool or a connection that is gone.
- **The record.** One audit entry with the NEW action `workspace-execution-changed` on the workspace names each of the two values that changed, with its old and its new value. The change of the pool has the same key and values as in an entry `unit-settings-changed`. The docs page names both actions, because each can change the pool. A request that changes neither writes no entry.
- **The order of the checks.** The sign-in, the refusal of a job token, `unit:read`, `unit:manage`, the body, for `agent` a pool for jobs in the namespace, and then the ID of the pool. Each request needs `unit:manage`, also one that changes nothing. So a caller without it learns no value of a field and gets the same answer for each pool ID.
- **The body.** The ID in the body can be absent. An ID of another workspace, a duplicate key and an unknown type are refused. An error names the field, and never the value.
- **A pool that is gone.** A `local` workspace does not keep its pool from a removal. When a later write sets it to `agent` with no pool, the write succeeds if the namespace has another pool for jobs. The start then answers with the reason, and a write of a pool repairs it.
- **Queued jobs.** A job keeps the pool that its start chose. A write changes the pool of later jobs only, and a claim never reads the unit settings to choose a pool.
- **The create.** `POST /api/v2/organizations/{organization}/workspaces` makes a `local` workspace. Main ignores each attribute except the name and the project. This change refuses an `execution-mode` other than `local` and an `agent-pool-id` that is not empty with 422, so that no person gets a `local` workspace after a request for `agent`. The text of the 422 says to make the workspace first, and then to set the mode and the runner pool with one `PATCH` of the workspace, which this change serves. The CLI sends neither field.
- **The version that the CLI sets.** After it makes a workspace with the `cloud` block, the CLI sends a `PATCH` with `terraform-version`. The table refuses another version than the one of a read, and the CLI continues with a note, as it does on main, which has no such route. The `remote` backend sends the version in the create, where the server ignores it.

The slice that adds `tfe.v2.2` needs three more facts. The resource `tfe_workspace` sends other settings with values that OpenDustpan does not have, and it reads parts of a workspace that main does not answer. The destroy of `tfe_workspace_settings` gets 422, the provider hides the error, and the workspace stays `agent`. With `remote_state_consumer_ids`, the mode changes and then the next request of the provider gets 404.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns `runner.ErrPoolRequired`, which main has. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The adapter maps `runner.ErrPoolRequired` to 409 and a JSON:API error with the code `runner.pool-required`, which main has in `internal/errcode/catalog_runner.go`. The meta args are `purpose` (`jobs`) and `feature` (`remote-plans`). With several pools and no choice in the unit settings, a start answers 422 `job.unsupported`, as for the jobs API.
- **The last pool.** `runner.PoolStore.DeletePool` returns the NEW sentinel `runner.ErrPoolNeeded` when the pool is the last one with the purpose `jobs` and a unit of the namespace needs a pool. The error holds the number of these units, and nothing about the tool: the store counts them. The adapter maps it to 409 with the NEW code `runner.pool-needed`, the number, and the way out: set the workspaces to `local` first. The same rule holds for each other write that takes the last pool from the namespace, for example an installation pool that loses its access to the namespace. Main has no such pool today.
- **A pool that an `agent` workspace names.** `DeletePool` returns the present `runner.ErrPoolInUse` (409 `runner.pool-in-use`) also for such a pool, when it is not the last one. Main returns it only for a job that did not end and for a sweep target. A workspace that uses the default of the namespace needs only the rule of the last pool. When both rules match, the answer is `runner.pool-needed`, because it names the way out.
- **No order leaves an `agent` workspace with no pool.** The count runs in the transaction of the removal. The set to `agent` reads the pools in its own transaction. Both transactions take the same lock of the namespace, so one of them sees the other.
- **An emergency is not blocked.** A person can always revoke each runner of the pool. The pool still exists, so `operations` stays `true`, and a run waits or says why.
- **A restore or a deleted namespace.** When a restore gives an `agent` workspace with no pool, a start answers 409 `runner.pool-required`, and `opendustpan doctor` names the workspace. A deleted namespace has no live workspace and serves no run.
- **Structure.** One sentinel and one code serve every feature. The check reads the pool store of the namespace only.
