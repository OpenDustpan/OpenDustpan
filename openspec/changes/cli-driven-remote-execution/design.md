## Context

The OpenTofu cloud block drives runs through the TFE-compatible API. ADR 254 ships speculative plans on runners. The apply stays open in ADR 254 decision 10, so the roadmap step stays partly open until the owner accepts the partial scope.

## Decisions

1. **Keep slice 1 unchanged.** Upload a configuration version as a file set with archive checks. Start a plan job with source kind cli and only the fixed arguments refresh, refresh-only, target-addrs, replace-addrs and is-destroy. Seal run variables. Read the log through a signed URL. Answer poll routes without 404. Refuse every apply route. The adapter check runs before a run exists. The gate check runs after, so the run ends as errored.
2. **Leave the apply for its own ADR.** The apply mapping, the stored plan, auto-approve, the saved plan of -out and the remote backend stay open. Cancel of a plan cancels its job. Masking covers the exact value across chunk bounds. Derived values stay a documented limit. A rotation of the log URL signing key ends live URLs, and the CLI asks the runs API for a new one.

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
T --> J[pkg/job]
R[internal/api/runnerapi] --> J
R --> F[pkg/source/fileset]
T --> F
L[pkg/launcher/run] --> F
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
| Signed log read | Log URL expired or key rotated | The CLI asks the runs API for a fresh log-read-url and resumes | job keeps running, log read resumes |

## The parts that main does not have

### The file set of an upload

`pkg/source/fileset` holds the format of ADR 199 decision 3 with the exact form of RFC 74 section 3. It imports the standard library and `internal/jcs`, the RFC 8785 writer that moves out of `internal/selfservice` (ADR 199 decision 10). The launcher imports it.

- `Convert` reads the tar.gz of the CLI one time and writes the canonical tar file. It accepts regular files, directories and symbolic links. It drops the directory entries, because a file set has none. Every other entry refuses the archive. It never repairs a path, a target or a duplicate name.
- The mode of a file becomes `executable` when the owner may execute it, else `file`. A file set has no other mode.
- `Read` checks a manifest against its digest. `Unpack` parses no header. It makes each header from the manifest and compares the bytes, checks the hash of each file, and writes through an `os.Root` into an empty directory.
- An empty directory of the configuration is not in the checkout. The docs page says so.
- The limits are those of RFC 74 section 6: 10,000 entries, 64 MiB of content, 16 MiB for one file and 4 MiB for the manifest. The gzip stream has a limit of its own, so a small archive cannot become a large one.

### The run and its configuration version

Two tables in the baseline of both dialects, in the domain package `workspace`, because no other tool has them. Each row names the workspace by its stable ID.

- `configuration_versions`: the ID `cv-`, the workspace, the creator, `speculative`, the state (`pending`, `uploaded`, `errored`), the hash of the upload token and its expiry, the digest, the sealed manifest, the blob key and the item key of the tar file.
- `remote_runs`: the ID `run-` and the ID of the job without its prefix, the workspace, the configuration version, the principal, the message, and the reason of a run that has no job.

The server makes the ID of the job before the start and stores the run first. `StartRequest` gets the field `ID`, which no API sets. So a crash between the two writes leaves a run with no job. A read of such a run answers `errored` after 1 minute, and never `pending` with no end.

### The upload

The `upload-url` has the capability token of `ScopeUpload`, as the state upload has. The token is random, works one time and ends after 15 minutes. The server stores only its hash. The handler takes a slot of the body gate, converts the body to a spool file, seals the tar file with its own item key, and sets the version to `uploaded` in one fenced transaction. A failure sets `errored`, with a reason that names the entry by its number and not by its text.

### The source and the variables of a job

- `job.Spec` gets `FileSet`, the digest, and `Variables`, the names of the run variables. A spec has a `Location` or a `FileSet`, never both. The unexported constructor of the pair checks this.
- The values are in one sealed blob with its own item key. The spec, the job document, the audit entries and the start hash hold the names only.
- The session gets `GET /runner/v1/session/files/manifest`, `GET /runner/v1/session/files/tar` and `GET /runner/v1/session/variables`. No request names a file set or a job: the server reads both from the claim. The `Assignment` gets `fileSet` (the digest, the sizes) and `variables` (true or false), with a new assignment version. A runner with an older launcher does not get the claim.
- The launcher checks and unpacks the file set as the step user. It writes the variables to a file in the directory of the step, on the memory volume, with mode 0600, and adds `-var-file=` with its path to the plan step. The file goes away after the step.

### Masking

The CLI sends each value as an HCL expression, so the text `"s3cr3t"` arrives with its quotes. The launcher adds the expression, and each string in it, to the masker of each step. The masker does not hide a value shorter than 4 bytes (`launcher.MinMaskLen`), because it would hide common text. So the requirement "Variables stay secret" holds for a string of 4 bytes or more. The docs page gives this limit, and names the environment and the profile of the runner as the place for a short secret. Numbers and booleans are not masked.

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
| `POST /api/v2/runs` | `unit:run-plan` | 201 |
| `GET /api/v2/runs/{run_id}` | `job:read` | 200 |
| `GET /api/v2/runs/{run_id}/run-events` | `job:read` | 200, an empty list |
| `POST /api/v2/runs/{run_id}/actions/cancel` | `job:cancel` | 202 |
| `POST /api/v2/runs/{run_id}/actions/apply` and `/discard` | `job:read` | none, the refusal of ADR 254 decision 7 |
| `GET /api/v2/plans/{plan_id}` | `job:read`, and `job:read-logs` for `log-read-url` | 200 |
| `GET /api/v2/logs/{job_id}/{phase}/{expiry}/{mac}` | the signature, then `job:read-logs` of its principal | 200 |
| `GET /api/v2/organizations/{organization}/runs/queue` and `/capacity` | `namespace:read`, jobs filtered by `job:read` | 200 |
| `PATCH /api/v2/workspaces/{workspace_id}` with `execution-mode` | the action that manages the workspace | 200 |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The adapter maps `runner.ErrPoolRequired` to 409 and a JSON:API error with the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The meta args are `purpose` (`jobs`) and `feature` (`remote-plans`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason.
- **The last pool.** `runner.PoolStore.DeletePool` returns the NEW sentinel `runner.ErrPoolNeeded` when the pool is the last one with the purpose `jobs` and a unit of the namespace needs a pool. The error holds the number of these units, and nothing about the tool: the store counts them. The adapter maps it to 409 with the NEW code `runner.pool-needed`, the number, and the way out: set the workspaces to `local` first. The same rule holds for each other write that takes the last pool from the namespace, for example an installation pool that loses its access to the namespace. Main has no such pool today.
- **No order leaves an `agent` workspace with no pool.** The count runs in the transaction of the removal. The set to `agent` reads the pools in its own transaction. Both transactions take the same lock of the namespace, so one of them sees the other.
- **An emergency is not blocked.** A person can always revoke the runners or stop the pool. The pool still exists, so `operations` stays `true`, and a run waits or says why.
- **A restore or a deleted namespace.** When a restore gives an `agent` workspace with no pool, a start answers 409 `runner.pool-required`, and the check of the server names the workspace. A deleted namespace has no live workspace and serves no run.
- **Structure.** One sentinel and one code serve every feature. The check reads the pool store of the namespace only.
