## Structure

- An attachment is a value with unexported fields. Only `profile.NewAttachment`
  makes one, and it checks the ID, the object kind, the stable IDs, the tag and the
  position. So a store never gets an attachment with a name in place of an ID.
- The job service fixes the profiles, not the planner. `StartOnce` calls the
  planner first and sets `Spec.RefProtected` and `Spec.LocationSource` after it
  (`fixServerFacts`). So the profile port of the job service runs after `fixServerFacts`
  and `authorize`, and it reads the values that the server set. A planner that
  returns pins fails the start with `job.ErrInvalid`.
- `job.ProfilePin` has unexported fields. Only `job.NewProfilePin` makes one, and it
  checks each ID and revision. `OpenForJob` takes pins and never a tag, so a job
  open cannot read a revision that the spec did not fix.
- `OpenForJob` uses the `Actor` for the audit entry. The pin names the
  attachment authority by stable principal ID. The authority reader of
  `WithJobs` looks up that principal and the service checks its current grants.

## Contract

```go
// pkg/profile
type AttachmentID string // "pat-" and a slug

type AttachmentParams struct {
	ID        AttachmentID
	Profile   ID
	Object    identity.Object // namespace, collection or unit, with its stable ID
	Tag       TagName         // empty means latest
	Position  int             // 1 to 100
	Authority string          // stable principal ID
	CreatedBy string
	CreatedAt time.Time
	Version   int // 1 for a new attachment, plus 1 for each re-authorize
}

func NewAttachment(p AttachmentParams) (Attachment, error) // ErrInvalid

type AttachmentFilter struct {
	Namespace namespace.Name
	Profile   ID              // empty means each profile
	Object    identity.Object // the zero value means each object
	After     AttachmentID
	Limit     int
}

type Attachments interface {
	// Attach: ErrInvalid, ErrNotFound (profile, tag), ErrUnknownObject,
	// ErrConflict (same profile or position on the object), ErrLimit,
	// namespace.ErrFenced, namespace.ErrNotFound.
	Attach(ctx context.Context, a Attachment, fence namespace.Fence, e []audit.Entry) error
	// Attachment: ErrNotFound.
	Attachment(ctx context.Context, ns namespace.Name, id AttachmentID) (Attachment, error)
	// ListAttachments: ordered by ID. ErrInvalid for a limit below 1.
	ListAttachments(ctx context.Context, f AttachmentFilter) ([]Attachment, error)
	// AttachmentsFor: the live attachments that cover the unit, in merge order:
	// the namespace, the collection of the unit now, the unit, each by position.
	// ErrInvalid for an object that is not a unit with a stable ID,
	// ErrUnknownObject for a unit that is not live. A stored row that fails
	// NewAttachment is an error. The answer never leaves a row out.
	AttachmentsFor(ctx context.Context, unit identity.Object) ([]Attachment, error)
	// Reauthorize: sets the authority of the attachment at the version of at.
	// ErrConflict, ErrNotFound, namespace.ErrFenced.
	Reauthorize(ctx context.Context, at AttachmentAnchor, authority string,
		fence namespace.Fence, e []audit.Entry) (Attachment, error)
	// Detach: ErrNotFound, ErrConflict for another version, namespace.ErrFenced.
	Detach(ctx context.Context, at AttachmentAnchor, fence namespace.Fence, e []audit.Entry) error
}

type AttachmentAnchor struct {
	Namespace namespace.Name
	ID        AttachmentID
	Version   int
}

const MaxAttachmentsPerObject = 20

var ErrUnknownObject, ErrSecretVariable error
var ErrAttachmentAuthority error // wraps identity.ErrDenied

// WithJobs gives the service the attachments and the reader of an attachment
// authority. The reader answers the principal with the stable ID, with its subject
// and kind as they are now. ErrAttachmentAuthority for a principal that is disabled,
// deleted or not in the namespace. Each other error fails closed.
func WithJobs(
	attachments Attachments,
	authority func(ctx context.Context, ns namespace.Name, id string) (identity.Principal, error),
) Option

// FixForUnit resolves the attachments of the unit to pins, in merge order, and
// opens nothing. It checks the authority of each attachment, and it evaluates what
// needs no secret (the table "Refusals at job start"). No attachment answers no pin.
func (s *Service) FixForUnit(ctx context.Context, unit identity.Object) ([]job.ProfilePin, error)

// JobOpen is the input of OpenForJob. The server fills it from the stored job.
type JobOpen struct {
	Job      string
	Phase    job.PhaseKind
	Step     string
	Unit     identity.Object // supplies the namespace and tool
	Profiles []job.ProfilePin
}

type JobValues struct {
	Files     []JobFile         // the variable and the content
	Variables map[string]string // never a secret
	Values    json.RawMessage   // exports.opentofu
	Secrets   [][]byte          // each secret leaf that feeds Files or Values
	Withheld  []string          // each export that needs a secret that the phase does not get
}

// The phase plan gets the secrets with $access read, the phase apply those with
// $access write, and both get a secret with no $access. Another phase gets none.
// The open does not decrypt another secret. Its value is unknown, and so is each value
// that reads it, also through imports. So nothing in the answer depends on it. The
// open removes each file that holds an unknown value, as a whole, and never gives the
// value that it replaced. The audit entry and the log of the step name it.
//
// A variable of OpenTofu that reads a secret with an access stops the start and the
// open. OpenTofu keeps its variables in the saved plan, so the apply gets a read secret
// that its open neither decrypts nor names for the mask.

// OpenForJob: ErrAttachmentAuthority, ErrNotFound, ErrRetracted, ErrInvalid (a
// reference that no pin holds), ErrFinal, ErrNeverStore, ErrSecretVariable,
// ErrProvider, ErrReference, ErrLimit. An error answers no value.
// It writes the audit entry before it answers. When the write fails, it answers the
// error and no value.
func (s *Service) OpenForJob(ctx context.Context, a *Actor, in JobOpen) (JobValues, error)

// pkg/job. The type is the field Profiles of ServiceConfig, and it is not exported.
// NewService refuses a config without it.
type profileFixer interface {
	// FixProfiles answers the pins of a job of unit, in merge order.
	FixProfiles(ctx context.Context, unit identity.Object) ([]ProfilePin, error)
	// HasProfiles tells if an attachment covers the unit. It checks no authority.
	HasProfiles(ctx context.Context, unit identity.Object) (bool, error)
	// CheckLocation answers ErrSecretsWithheld when the connection or the repository of
	// l is not that of the settings of the unit, or of the default of its namespace. The
	// error names the setting that differs.
	CheckLocation(ctx context.Context, unit identity.Object, l Location) error
}

func NewProfilePin(p ProfilePinParams) (ProfilePin, error) // ErrInvalid

// CheckProfilePins checks the pins of one job of unit: the limits, the namespace,
// the stable ID of the unit and the merge order. The start, the write of the job row
// and the read of the job row call it. ErrInvalid.
func CheckProfilePins(unit identity.Object, pins []ProfilePin) error

// pkg/profile imports pkg/job, and not the other way. So each ID and name of a pin
// is a string.
type ProfilePinParams struct {
	Attachment, Authority string
	Object                identity.Object
	Root                  ProfileRevision   // ID, Name, Revision
	Reads                 []ProfilePinRead  // By, Reference, Target ProfileRevision
}

// Spec.Profiles []ProfilePin replaces Spec.Profile string.
var ErrSecretsWithheld error
```

`Assignment.Profile`, `DefaultedProfile` and the field `profile` of the job answer
go. `protocol.Assignment.Profile` stays, because a field of the protocol is never
removed. Until the delivery exists, it has the name of the first profile of the job,
so that a launcher refuses each tool step. Then the server leaves it empty. The new field is `Profiles
[]protocol.AssignmentProfile` (`json:"profiles,omitempty"`), with `name` and
`revision`. The launcher shows them in the log and asks for no profile by name.

Routes, under `/api/dustpan/v1/namespaces/{namespace}`:

| Method and path | Actions | Answer |
| --- | --- | --- |
| `GET /profile-attachments` | `profile:read` on the namespace | 200, `{"attachments": [...], "nextPageToken": ""}`. Filters `profile` and `unit`. `pageSize` 1 to 100, `pageToken`. |
| `POST /profile-attachments` | `profile:attach` and `profile:open` on the profile, `unit:manage` on the object | 201 and `ETag`. Takes `Idempotency-Key`. |
| `GET /profile-attachments/{attachment}` | `profile:read` on the profile | 200 and `ETag` |
| `DELETE /profile-attachments/{attachment}` | `profile:attach` on the profile, `unit:manage` on the object | 204. Needs `If-Match`. Takes `Idempotency-Key`. |
| `POST /profile-attachments/{attachment}/reauthorize` | as `POST` | 200 and `ETag`. Needs `If-Match`. Takes `Idempotency-Key`. |

Request of `POST`:

```json
{"profile": "payments/aws-prod",
 "object": {"kind": "unit", "id": "<unit ID>"},
 "tag": "latest", "position": 1, "reason": "Deploys need the account"}
```

`kind` is `namespace`, `collection` or `unit`. `id` is absent for `namespace`.
`reason` is optional. `DELETE` and `reauthorize` take it as the query parameter `reason`.
The answer has `id`, `profile`, `object` (`kind`, `id` and `name`, the name at the
time of the read), `tag`, `position`, `authority` (the stable ID of the principal),
`createdBy` and `createdAt` (RFC 3339). A missing `If-Match` answers 428, a stale one 412.

A caller with no principal record, for example the bootstrap admin token, has no
stable ID. An attach or a re-authorize by this caller answers 403
`profile.attachment-authority`: "This credential has no principal. Attach the
profile as a user or a service account."

Error codes of the attachment routes: `profile.not-found` (404),
`profile.object-not-found` (404, `ErrUnknownObject`), `profile.conflict` (409),
`profile.limit` (422), `profile.invalid` (400), `profile.attachment-authority` (403).
`ErrAttachmentAuthority` wraps `identity.ErrDenied`. The shared error writer answers a
denial with 403 or 404 only, so the status is 403 with this code. A test sends this error through each error table.

### Refusals at job start

Each refusal answers before the store writes a job, and writes one audit entry with
the outcome denied. The error names the attachment and the profile, never a value.

| Cause | Sentinel | Status and code |
| --- | --- | --- |
| The ref is not protected, or the start names a commit | `job.ErrSecretsWithheld` | 409 `job.secrets-withheld` |
| The location is not the connection and repository of the settings | `job.ErrSecretsWithheld` | 409 `job.secrets-withheld` |
| The authority is not live, or lacks an action | `profile.ErrAttachmentAuthority` | 403 `profile.attachment-authority` |
| A pinned revision is retracted | `profile.ErrRetracted`, a new sentinel | 409 `profile.retracted` |
| A narrower attachment replaces a final value | `profile.ErrFinal` | 422 `profile.final` |
| A never-store value in `exports.opentofu` of an OpenTofu unit | `profile.ErrNeverStore` | 422 `profile.never-store` |
| A secret in `exports.variables` | `profile.ErrSecretVariable` | 422 `profile.secret-variable` |
| A variable name outside the rule of "Delivery" | `profile.ErrInvalid` | 400 `profile.invalid` |
| One variable from two exports: two files, or a file and a variable | `profile.ErrInvalid` | 400 `profile.invalid` |
| An export that has not the shape of "Shapes" | `profile.ErrInvalid` | 400 `profile.invalid` |
| An import with `merge: false`, or an expression that reads `profiles[...]` or `imports[...]` | `profile.ErrReference` | 422 `profile.reference` |
| An enforced gate at `profile.open` on the unit, its collection, its namespace or the installation | `job.GateError` | 403 `job.gate-enforced` |
| A provider block | `profile.ErrProvider` | 422 `profile.provider` |
| A profile with `checks` | `profile.ErrInvalid` | 400 `profile.invalid` |
| A reference that does not resolve, or a cycle | `profile.ErrReference`, `profile.ErrImportCycle` | 422, with the code on main |
| More than 64 revisions in the whole job | `profile.ErrLimit` | 422 `profile.limit` |

The marks of a value come from the syntax tree, so the start finds a secret with no
decrypt. An expression can read below a computed map: `db: ${ values.m }` and then
`${ values.db.password }`. So the marks of a path are the marks of each leaf at the
path, below it and above it. The code on main takes the first two only
(`marksOf`, `pkg/profile/open_merge.go`).

Some checks need the values: the size limits, and a shape that depends on the result
of an expression. `OpenForJob` makes them, and the step fails.

Each sentinel keeps the status that it has on main. `ErrRetracted` is new, so that a
retraction does not answer as a bad request.

A job of the write-back executor runs no tool step, so its start fixes no profile
and refuses nothing here.

A replay of a detach needs `profile:attach` and `unit:manage` on the namespace,
because the attachment does not exist. A caller with the same actions on the
namespace can detach a damaged attachment. `InUseError` names at most 10 objects
that the caller may read, and gives the count of all.

### The location of a job

`jobRefProtected` compares the name of the branch only. A caller with
`unit:run-plan` and `unit:define-steps` can name another repository in `location`,
and its branch `main` would count as protected. So the start also compares the
connection and the repository of the effective location with the settings of the
unit. A webhook start names a location with the same repository and another ref, so
it passes this check, and the ref rule decides (ADR 409 decision 1).

The rule is a decision of the lead (2026-12-22). No ADR has it.

- **What it compares.** The connection by its stable ID. The settings of a unit hold no
  ID of a repository, only its path, so the check compares the exact path. A git host
  may give a free path to another repository after a rename. That repository must then
  also be one that the connection can read. The check does not see that case until
  #5836 adds a stable ID.
- **When.** At the job start, and at each open for the job, because the settings of the
  unit can change in between. The open compares the location in the stored job with the
  settings of that time. A difference fails the step. The open also compares the ref of
  the stored job with the protected branches of that time, because they can change too.
- **The refusal.** It names the setting that differs, `connection` or `repository`, and
  writes an audit entry.
- **What it does not compare.** The directory. Another directory of a protected branch
  holds reviewed code too.

**The approved location (lead, 2026-12-22).** `unit:manage` alone can change the
connection and the repository in the settings of a unit. A person could so point a
covered unit at their own repository. Two layers stop this, and neither relies on the
other.

- **The write.** A PUT, a bulk PUT or a DELETE of the settings that changes the effective
  connection or the repository of a covered unit needs `profile:attach` and
  `profile:open` on each profile that covers it, also through its collection or its
  namespace. The check is the check of an attach, imports included. The refusal is 403
  `access.denied` with a denied audit entry. It names the first profile that the caller
  lacks, only when the caller may read that profile.
- **The first location.** A covered unit with no repository in its settings takes its
  first one from a caller with the actions above. For the profile of an attachment on its
  collection, `collection:create-unit` on that collection is enough: ADR 203 decision 4
  accepts that a person who can make a unit in an attached collection gets the profile.
  An attachment on the unit or on the namespace has no such case.
- **The stored location.** The row of the settings keeps `approved_connection` and
  `approved_repository`. The store sets them only when the caller passes an approval
  for the exact effective location of the write. A write with no approval leaves both, so
  a new writer that skips the check gets a location that no job can use. The service
  approves a location in three cases: no profile covers the unit, the caller has the
  profile actions, or the write is an accepted first location. The transaction of the
  write reads the attachments again, and it answers 412 when they are not the ones of
  the check.
- **No approval.** An empty approved location on a covered unit refuses the job. No read and
  no restore fills it. Both columns are in both baselines, in the backup and in the
  portable backup.
- **What a person sees.** The settings API shows the approved location next to the effective
  one. The audit entry of a write names the old and the new approved location, also when
  no other field changed. The guide says to read the locations of the units before an
  attach, and again after it: a person with `unit:manage` can change the location of a
  unit until the attach.
- **A new default connection.** It changes the location with no write and with no new
  version of the settings. So a person approves it only when the write names the
  connection by its ID. A save with an empty connection keeps the stored location, also
  for a caller with the profile actions. A client that sends the same settings again
  approves nothing unseen. The first repository of a unit is the one exception.
- **A move into an attached collection.** The move keeps the approved location. ADR 203
  decision 4 accepts the profile for each unit in the collection. The guide says to read
  the location of a unit before a move.
- **The start and each open.** `CheckLocation` compares the job with the settings and
  with the stored location. A change of the default connection of the namespace changes
  no row, so the comparison finds it. The error says that a person with `profile:attach`
  and `profile:open` on the profiles saves the settings again and names the connection.
- **The protected branches.** The source filter needs `namespace:manage-runners` today and no
  profile action. A holder of that action can make a branch protected. The same person
  can make a runner pool, and a runner reads what it gets for a job. The guide names the
  action as one that reaches the secrets.

A holder of `unit:define-steps` can write a step that reads each value of the
profile. The guide says this. The rule does not try to stop it (ADR 203 decision 4:
"The job is not a hard boundary").

### Pins and references

`FixForUnit` walks the documents from each attached revision. For each import it
stores the profile that holds the reference, the text of `reference.String()`, and
the ID and the revision of the target. An import can be a map with `at`, and this
text is the same for both forms. `@tag` gives the revision of
the tag now, `@number` gives this number, and no `@` gives the tag `latest`.

The start looks up the live profile with the name. Its ID must be in
`Revision.Reads` of the referring revision, which the save resolved. If not, the
start fails with `profile.ErrReference`: the profile was deleted and made again.
`CheckRestoreReads` on main uses the same rule. `Reads` is a set of IDs and does not
say which name gave which ID. Main cannot rename a profile, so one name cannot take
the ID of another. A change that adds a rename must first store the pairs of text
and ID, because two swapped names would pass this rule. The open finds each reference in the
pins by the pair (referring ID, text). A reference that no pin holds fails with
`profile.ErrInvalid`. The open never looks up a name.

Main drops the `@tag` of an import and reads the newest revision (`resolveDoc`,
`pkg/profile/open_resolve.go`). The job path does not call this code for a name.

Main also merges an import with `merge: false`, and its evaluator knows only
`values`. ADR 201 decision 3 keeps such an import out of the values. So the job path
refuses `merge: false`, `profiles[...]` and `imports[...]` at the start until the
evaluator supports them. The attach still checks `profile:open` on each of them.

The walk of the imports reads at most 256 names, 4 times the limit of the revisions.
A pin holds only the imports that its attached profile reaches, with no cycle.

### Merge and exports

The job is one document with no values of its own. It imports each attached profile
in merge order, so one merge rule serves imports and attachments:

1. Each profile evaluates each expression of `values` and `exports` in its own tree
   (ADR 201 decision 4). It never sees a value of a wider or a narrower attachment.
   The own values compute in the order of their dependencies, also in a list. A cycle
   is `profile.ErrReference`. So is an expression that reads `context`, `providers`,
   `rotators`, `imports` or `profiles`: the start refuses it.
2. A computed value replaces the earlier value as a whole. The computed `values` and
   `exports` merge key by key. A later one wins, a `null` removes the key, and a list
   or a scalar replaces the earlier value. A `$final` null stays.
3. A `$final` value of a wider attachment stays. A replace or a remove fails with
   `profile.ErrFinal`, which names the path, the profile of the final value and the
   attached profile that replaces it. A leaf with the same origin profile and the
   same revision is not a replace: the namespace attaches `base`, the unit attaches
   `app`, and `app` imports `base`.
4. The marks go with each leaf. `profile.MergedExports(exports Exports, consumer
   Consumer) (Exports, error)` then picks the keys of the consumer from the merged
   exports. It and `ExportsFor` use the same allowlist, `consumerKeys`, and the same
   `proxyOnlyForJobProxy`.

So one file name or one variable name in two attachments is a merge with a stated
winner. Two files with different names can still set one variable. After the merge,
`FixForUnit` refuses each variable that two exports set, across `files` and
`variables`, and names both. The launcher keeps its own check of a duplicate.

**Shapes.** `exports.variables` is a map from a name to a text, a number or a
boolean. A number and a boolean become their JSON text. A list, a map and `null` are
refused. `exports.opentofu` is a map from an OpenTofu variable name
(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`) to any JSON value. `exports.files` has the shape
that main checks. The limits hold for the whole job: 64 revisions, 4 MiB
of values, 16 levels of imports. The limits of an open of a person hold too: 60 seconds
for the reads and the computing together, 500,000 stored paths, and 32 MiB of text in the
paths. A merge stores each path of its source again. The computing alone has 15 seconds.
The loader counts the paths of a document before it keeps the document, and it reads one
revision one time.

### Time of the checks

| Event during a job | Effect |
| --- | --- |
| A new revision, a moved tag, a detach, a re-authorize | None for this job. The pin holds the attachment, the object, the authority and each revision. |
| The pinned authority loses an action, or is disabled | The next open fails with `profile.ErrAttachmentAuthority`. |
| A retraction of a pinned revision | The next open fails with `profile.ErrRetracted`. A retraction says that nobody opens the revision. |
| A delete of a pinned profile | Refused with `profile.in-use` while the job is not terminal. |
| The unit moves to another collection | None for this job. The next job gets the attachments of the new collection. |
| The collection of a pinned attachment is deleted | The next open fails with `profile.ErrAttachmentAuthority`: nobody holds `unit:manage` on an object that does not exist. |

The detach rule follows ADR 203 decision 5: "A later change of an attachment or of a
tag does not change the job". To stop a running job, cancel it or remove the grant.

The job row holds the pins, so no table repeats them. A second copy could be
different from the job after a restore.

- **Create.** The write of the job checks in its transaction that each pinned
  profile and each import is live. A profile that was deleted after `FixForUnit`
  fails the start with `profile.ErrNotFound`, and no job exists.
- **Delete.** The transaction of the delete reads the jobs of the namespace that are
  not terminal and whose body holds the ID of the profile, as text or with a JSON
  escape, and decodes them. A job that names the ID in another field does not block the
  delete. The read checks at most 1000 jobs and 64 MiB of bodies. If either limit
  prevents a complete count, the delete is refused and the message says how many
  readers the server found before it stopped. A namespace has at most 1000 open jobs, so a delete holds the
  lock of the namespace for a bounded time. `InUseError.Jobs` names at most
  10 jobs, and the service leaves out each job that the caller may not read. The
  message gives the number of readers, also to a caller who may read none of them, as it
  does for attachments. The two writes
  hold the fence of the namespace, so they cannot run at the same time.
- **Damaged job.** A job that does not decode, and whose body holds the ID, blocks the
  delete: another version of the server may read it. `CancelDamaged` ends it. A
  damaged job whose body does not hold the ID does not block the delete. No version of
  the server wrote such a pin, and an open for a deleted profile fails closed.

**A retry of a start.** The job store compares the specs of two starts with one
idempotency key (`sameSpec`). It leaves the pins out: a retry after a new revision
answers the first job with its first pins, and not a key conflict.

Stored schema, both dialects, table `profile_attachments`:

| Column | Type | Rule |
| --- | --- | --- |
| `namespace_id` | text | |
| `id` | text | primary key with `namespace_id` |
| `profile_id` | text | foreign key to `profiles` |
| `object_kind` | text | `namespace`, `collection` or `unit` |
| `object_id` | text | empty only for `namespace` |
| `tag` | text | 1 to 63 bytes, `latest` stored as itself |
| `position` | integer | 1 to 100 |
| `authority_id` | text | stable principal ID, not empty |
| `created_by`, `created_at_ms` | text, integer (Unix milliseconds) | |
| `version` | integer | 1 or more |

Unique: `(namespace_id, object_kind, object_id, profile_id)` and
`(namespace_id, object_kind, object_id, position)`. Index: `(namespace_id,
profile_id)`. The purge of a unit and the delete of a collection remove their
attachments in the same transaction. The table is in `backup.Tables` and in the
portable spec.

### Delivery

Runner protocol, `CredentialsResponse`:

```go
Variables []CredentialVariable `json:"variables,omitempty"` // name, value; never a secret
Values    json.RawMessage      `json:"values,omitempty"`    // exports.opentofu as one JSON object
Secrets   [][]byte             `json:"secrets,omitempty"`   // each secret that feeds Files or Values
Profiles  []AssignmentProfile  `json:"profiles,omitempty"`  // the revisions that the server opened
```

- **Proof of the open.** The launcher compares `Profiles` with those of the
  assignment, and fails the step when they differ. Without this check, a server that
  opens no profile gives an empty answer, and OpenTofu plans with its defaults.

- **Order on the server.** The open and its audit entry come before the job token is
  issued. A refused open answers no token and no value.
- **Variables.** A name matches `^[A-Za-z_][A-Za-z0-9_]{0,127}$`. A value has no NUL
  and at most 32 KiB. The rule refuses `PATH`, `HOME`, `TMPDIR`, `SHELL`, `ENV`,
  `BASH_ENV`, `IFS`, `NODE_OPTIONS`, `PYTHONPATH`, `PYTHONSTARTUP`, `PERL5OPT`,
  `RUBYOPT`, each proxy variable in both cases, each name of `CheckFileVariable`, and
  each name that starts with `LD_`, `DYLD_`, `GIT_`, `SSH_`, `TF_`, `TOFU_`, `PULUMI_`,
  `DUSTPAN_`, `OPENDUSTPAN_`, `RUNNER_`, `BASH_FUNC_`, `XDG_` or `NPM_CONFIG_`. It also
  refuses the other variables that load code into an interpreter or a library, for
  example `PERL5LIB` and `OPENSSL_CONF`. One function,
  `profile.CheckRunVariable`, holds the rule. The job start and the launcher call it.
  A value for a `TF_VAR_` variable goes into `exports.opentofu`.
- **A clash with a step.** A variable that `Step.Env` sets too fails the step before
  the tool starts. The error names the variable and the step.
- **Masks.** The launcher adds each of `Secrets` to the masker before it writes a
  file. The server sends each secret leaf, also a leaf that is only a part of a file.
  For a leaf with more than one line it sends each line of 4 or more bytes too. It
  adds the JSON-escaped form of each leaf and each line, and the base64 form of each
  leaf, when they are different. A line gets no base64 form.
  OpenTofu changes each string to the Unicode form NFC, so the server sends the same
  forms of the NFC text too, when it is different. The NFC text must also have 4 bytes.
- **Computed texts.** An expression can make another text from a secret, for example
  its upper case or a part of it. The server marks each text, number and key in the
  result of such an expression, except a literal of the expression and a text at its
  reads. When a delivered value holds a marked text, the text gets the same forms as a
  secret. The search is exact for a text that JSON does not change. A text with a
  character that JSON escapes always counts as held. A boolean and a null get none.
  The expressions of one job make at most 1024 such texts.
- **Limit of the computed texts.** The log hides the whole result of an expression and
  not each part of it. In `${ "pw=" + upper(values.k) }` the marked text is the result
  with `pw=`. In `pw=${ upper(values.k) }` it is the upper case alone, so this form
  hides more. The page of the profiles says so.
- **Later steps.** A tool can leave a value in a file, for example in a plan. So the
  launcher keeps the masks for each later step of the phase. It does not store them.
  After a restart of the launcher, a hook step after a tool step with a profile fails.
- **Mask limits.** The masker holds `launcher.MaxMaskValues` = 4096 values of at most
  64 KiB. The run variables of a job take at most 3840 places. They also hold the
  tokens of the job and each whole file. So the server sends at most 184 forms with
  at most 1 MiB in total, and 72 places stay for the launcher: 64 files and 8 tokens.
  Each form is at most 64 KiB, so a secret of more
  than 48 KiB does not fit, because of its base64 form. Above a limit, `OpenForJob`
  fails with `profile.ErrLimit`, which names the path. The launcher fails the step
  when its masker is full, and never drops a value.
- **Plan summary.** OpenTofu does not mark a value of a profile as sensitive, so the
  summary of the server would show it. The launcher keeps the output of
  `tofu show -json` and marks it before the upload (`tofuplan.MarkTexts`). It reads the
  plan with the parser of the summary, so both read it in the same way. The server learns
  no secret for this and stores none. An address has no mark, so `[masked]` replaces the
  text there. When the launcher cannot mark the plan, the phase fails. A person who can
  write the code can still print another form of a secret, as in the log.
- **Short secrets.** The masker does not hide a value of 1 to 3 bytes. So
  `OpenForJob` refuses such a secret leaf in an export with `profile.ErrInvalid`,
  which names the path. It refuses a computed text of 1 to 3 bytes too. An empty
  secret passes.
- **A loaded server.** All expressions of the server share one limit of runs. An open
  waits for a free run until its time ends, and then fails with
  `namespace.ErrUnavailable`, so the launcher asks again. It is no denial.
- **The values file.** The launcher writes `Values` to `profile.tfvars.json` with the
  code of the credential files: on the memory-backed volume, as the step user, with
  mode 0600. It adds `-var-file=<path>` directly after the subcommand when argument 1
  of the step is `plan`, `refresh`, `apply` with no plan file, or `destroy`, and
  argument 0 is `tofu`. The server marks the steps that take the file at the start
  (the new field `protocol.Step.TakesValues`, `json:"takesValues,omitempty"`), so the launcher never guesses from a custom command.
  An `apply` of a saved plan gets no flag, because the plan holds the values.
- **Versions.** `runner.AssignmentVersion` rises by 1. The claim never gives an
  operation above the version that a runner sends. So an old runner gets no new job
  at all after the server update, also a job with no profile, until its update. The
  release note says to update the runners. `TestAssignmentVersionFields` gets a row
  for each new field.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Attach body | handler | strict decode, kind allowlist, ID and tag rules | `TestAttachHostile` |
| Attach | service | the three actions, `profile:open` on each import | `TestAttachAuthority` |
| Attach | store | the stable IDs live in the namespace of the fence | `profiletest.RunAttachments` hostile rows |
| Job start | job service | protected ref, own location, no pins from the planner | `TestStartProfiles` |
| Job start | profile service | authority, retracted revision, references by ID, the refusal table | `TestFixForUnit` |
| Credentials request | runner API | a step of the role `tool` of the live phase only | `TestCredentialsProfileHostile` |
| Job open | service | pins only, location and ref again, enforced gates again, authority again, retraction again, the refusal table again, limits | `TestOpenForJob` |
| Files and variables | launcher | `CheckRunVariable` again, clash with the step, size, mask before write | `TestProfileDelivery` |

Each refusal after the session check writes one audit entry with the outcome
denied. No entry, log line or error holds a value.
