## Structure

- An attachment is a value with unexported fields. Only `profile.NewAttachment`
  makes one, and it checks the ID, the object kind, the stable IDs, the tag and the
  position. So a store never gets an attachment with a name in place of an ID.
- The job service fixes the profiles, not the planner. `StartOnce` calls the
  planner first and sets `Spec.RefProtected` and `Spec.LocationSource` after it
  (`fixServerFacts`). So the port `job.ProfileFixer` runs after `fixServerFacts`
  and `authorize`, and it reads the values that the server set. A planner that
  returns pins fails the start with `job.ErrInvalid`.
- `job.ProfilePin` has unexported fields. Only `job.NewProfilePin` makes one, and it
  checks each ID and revision. `OpenForJob` takes pins and never a tag, so a job
  open cannot read a revision that the spec did not fix.
- `OpenForJob` takes no `Actor`. The pin holds the authority as a stable principal
  ID, and the port `profile.Authorities` gives the live principal. So no caller can
  open for a job with the grants of another principal.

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

// Authorities reads the principal of an attachment authority.
type Authorities interface {
	// LivePrincipal answers the principal with the stable ID, with its subject and
	// kind as they are now. ErrAttachmentAuthority for a principal that is
	// disabled, deleted or not in the namespace. Each other error fails closed.
	LivePrincipal(ctx context.Context, ns namespace.Name, id string) (identity.Principal, error)
}

// FixForUnit resolves the attachments of the unit to pins, in merge order, and
// opens nothing. It checks the authority of each attachment, and it evaluates what
// needs no secret (the table "Refusals at job start"). No attachment answers no pin.
func (s *Service) FixForUnit(ctx context.Context, unit identity.Object) ([]Fixed, error)

// Fixed is one attachment at fixed revisions. The job service copies it into a pin.
type Fixed struct {
	Attachment AttachmentID
	Object     identity.Object // the object of the attachment, with its stable ID
	Authority  string          // stable principal ID
	Root       FixedProfile
	Reads      []FixedRead
}

type FixedProfile struct {
	ID       ID
	Name     Name // at the start, for people only
	Revision int
}

// FixedRead is one import or one read with profiles[...], in one revision.
type FixedRead struct {
	By        ID     // the profile whose document holds the reference
	Reference string // the reference as written, for example "aws/prod@stable"
	Target    FixedProfile
}

// JobOpen is the input of OpenForJob. The server fills it from the stored job.
type JobOpen struct {
	Namespace namespace.Name
	Job       string
	Phase     string
	Step      string
	Unit      identity.Object
	Access    Access // read for a plan and a refresh, write for an apply and a destroy
	Tool      string // the tool of the unit: it selects the export key of the tool
	Profiles  []Fixed
}

type JobValues struct {
	Files     []JobFile         // the variable and the content
	Variables map[string]string // never a secret
	Values    map[string]any    // exports.opentofu
	Secrets   [][]byte          // each secret leaf that feeds Files or Values
}

// OpenForJob: ErrAttachmentAuthority, ErrNotFound, ErrInvalid (a retracted
// revision, a reference that no pin holds), ErrFinal, ErrNeverStore,
// ErrSecretVariable, ErrProvider, ErrReference, ErrLimit. An error answers no value.
// It writes the audit entry before it answers. When the write fails, it answers the
// error and no value.
func (s *Service) OpenForJob(ctx context.Context, in JobOpen) (JobValues, error)

// pkg/job
type ProfileFixer interface {
	// FixProfiles answers the pins of a job of unit, in merge order.
	FixProfiles(ctx context.Context, unit identity.Object) ([]ProfilePin, error)
	// HasProfiles tells if an attachment covers the unit. It checks no authority.
	HasProfiles(ctx context.Context, unit identity.Object) (bool, error)
	// OwnLocation tells if the connection and the repository of l are those of the
	// settings of the unit, or of the default of its namespace.
	OwnLocation(ctx context.Context, unit identity.Object, l Location) (bool, error)
}

func NewProfilePin(p ProfilePinParams) (ProfilePin, error) // ErrInvalid

// Spec.Profiles []ProfilePin replaces Spec.Profile string.
var ErrSecretsWithheld error
```

`Assignment.Profile`, `DefaultedProfile` and the field `profile` of the job answer
go. `protocol.Assignment.Profile` stays, because a field of the protocol is never
removed: the server leaves it empty. The new field is `Profiles
[]protocol.AssignmentProfile` (`json:"profiles,omitempty"`), with `name` and
`revision`. The launcher shows them in the log and asks for no profile by name.

Routes, under `/api/dustpan/v1/namespaces/{namespace}`:

| Method and path | Actions | Answer |
| --- | --- | --- |
| `GET /profile-attachments` | `profile:read` on the namespace | 200, `{"items": [...], "nextPageToken": ""}`. Filters `profile` and `unit`. `pageSize` 1 to 100, `pageToken`. |
| `POST /profile-attachments` | `profile:attach` and `profile:open` on the profile, `unit:manage` on the object | 201 and `ETag`. Takes `Idempotency-Key`. |
| `GET /profile-attachments/{attachment}` | `profile:read` on the profile | 200 and `ETag` |
| `DELETE /profile-attachments/{attachment}` | `profile:attach` on the profile, `unit:manage` on the object | 204. Needs `If-Match`. Takes `Idempotency-Key`. |
| `POST /profile-attachments/{attachment}/reauthorize` | as `POST` | 200 and `ETag`. Needs `If-Match`. Takes `Idempotency-Key`. |

Request of `POST`:

```json
{"profile": "payments/aws-prod",
 "object": {"kind": "unit", "id": "<unit ID>"},
 "tag": "latest", "position": 1}
```

`kind` is `namespace`, `collection` or `unit`. `id` is absent for `namespace`.
The answer adds `id`, `profileID`, `authority` (`id` and `subject`), `createdBy`
and `createdAt` (RFC 3339). A missing `If-Match` answers 428, a stale one 412.

A caller with no principal record, for example the bootstrap admin token, has no
stable ID. An attach or a re-authorize by this caller answers 409
`profile.attachment-authority`: "This credential has no principal. Attach the
profile as a user or a service account."

Error codes of the attachment routes: `profile.not-found` (404),
`profile.object-not-found` (404, `ErrUnknownObject`), `profile.conflict` (409),
`profile.limit` (409), `profile.invalid` (400), `profile.attachment-authority` (409).

### Refusals at job start

Each refusal answers before the store writes a job, and writes one audit entry with
the outcome denied. The error names the attachment and the profile, never a value.

| Cause | Sentinel | Status and code |
| --- | --- | --- |
| The ref is not protected, or the start names a commit | `job.ErrSecretsWithheld` | 409 `job.secrets-withheld` |
| The location is not the connection and repository of the settings | `job.ErrSecretsWithheld` | 409 `job.secrets-withheld` |
| The authority is not live, or lacks an action | `profile.ErrAttachmentAuthority` | 409 `profile.attachment-authority` |
| A pinned revision is retracted | `profile.ErrInvalid` | 409 `profile.invalid` |
| A narrower attachment replaces a final value | `profile.ErrFinal` | 422 `profile.final` |
| A never-store value in `exports.opentofu` of an OpenTofu unit | `profile.ErrNeverStore` | 422 `profile.never-store` |
| A secret in `exports.variables` | `profile.ErrSecretVariable` | 422 `profile.secret-variable` |
| A variable name outside the rule of "Delivery" | `profile.ErrInvalid` | 422 `profile.invalid` |
| A provider block, or a profile with `checks` | `profile.ErrProvider`, `profile.ErrInvalid` | 422 `profile.provider`, `profile.invalid` |
| A reference that does not resolve, or a cycle | `profile.ErrReference`, `profile.ErrImportCycle` | 422, with the code on main |
| More than 64 revisions in the whole job | `profile.ErrLimit` | 422 `profile.limit` |

The marks of a value come from the syntax tree, so the start finds a secret with no
decrypt. The size limits need the values: `OpenForJob` checks them, and the step
fails.

### The location of a job

`jobRefProtected` compares the name of the branch only. A caller with
`unit:run-plan` and `unit:define-steps` can name another repository in `location`,
and its branch `main` would count as protected. So the start also compares the
connection and the repository of the effective location with the settings of the
unit. A webhook start names a location with the same repository and another ref, so
it passes this check, and the ref rule decides.

A holder of `unit:define-steps` can write a step that reads each value of the
profile. The guide says this. The rule does not try to stop it (ADR 203 decision 4:
"The job is not a hard boundary").

### Pins and references

`FixForUnit` walks the documents from each attached revision. For each import and
each `profiles[...]` read it stores the profile that holds the reference, the text
as written, and the ID and the revision of the target. `@tag` gives the revision of
the tag now, `@number` gives this number, and no `@` gives the tag `latest`.

The target ID comes from `Revision.Reads` of the referring revision, which the save
resolved. A name that now has another ID fails with `profile.ErrReference`: the
profile was deleted and made again, or renamed. The open finds each reference in the
pins by the pair (referring ID, text). A reference that no pin holds fails with
`profile.ErrInvalid`. The open never looks up a name.

Main drops the `@tag` of an import and reads the newest revision (`resolveDoc`,
`pkg/profile/open_resolve.go`). The job path does not call this code for a name.

### Merge and exports

The job is one document with no values of its own. It imports each attached profile
in merge order, so one merge rule serves imports and attachments:

1. Each profile evaluates each expression of `values` and `exports` in its own tree
   (ADR 201 decision 4). It never sees a value of a wider or a narrower attachment.
2. The computed `values` and `exports` merge key by key. A later one wins, a `null`
   removes the key, and a list or a scalar replaces the earlier value.
3. A `$final` value of a wider attachment stays. A replace or a remove fails with
   `profile.ErrFinal`, which names the path and both profiles.
4. The marks go with each leaf. `ExportsFor` then picks the keys of the consumer
   `launcher` and the tool from the merged exports.

So one file or variable name in two attachments is a merge with a stated winner, and
the job never gets it twice. The limits hold for the whole job: 64 revisions, 4 MiB
of values, 16 levels of imports.

### Time of the checks

| Event during a job | Effect |
| --- | --- |
| A new revision, a moved tag, a detach, a re-authorize | None for this job. The pin holds the attachment, the object, the authority and each revision. |
| The pinned authority loses an action, or is disabled | The next open fails with `profile.ErrAttachmentAuthority`. |
| A retraction of a pinned revision | The next open fails with `profile.ErrInvalid`. A retraction says that nobody opens the revision. |
| A delete of a pinned profile | Refused with `profile.in-use` while the job is not terminal. |

The detach rule follows ADR 203 decision 5: "A later change of an attachment or of a
tag does not change the job". To stop a running job, cancel it or remove the grant.

The delete reads the pins through the port `profile.JobReads` in the transaction of
the delete: `JobsReading(ctx, ns, id) ([]string, error)`, at most 10 job IDs.
`InUseError.Jobs` names them. The jobs that are not terminal have one row for each
pinned profile in `job_profiles` (`namespace_id`, `job_id`, `profile_id`), which the
job write makes and the end of the job deletes.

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
```

- **Order on the server.** The open and its audit entry come before the job token is
  issued. A refused open answers no token and no value.
- **Variables.** A name matches `^[A-Za-z_][A-Za-z0-9_]{0,127}$`. A value has no NUL
  and at most 32 KiB. The rule refuses `PATH`, `HOME`, `TMPDIR`, `SHELL`, `ENV`,
  `BASH_ENV`, `IFS`, `NODE_OPTIONS`, `PYTHONPATH`, `PYTHONSTARTUP`, `PERL5OPT`,
  `RUBYOPT`, each proxy variable in both cases, each name of `CheckFileVariable`, and
  each name that starts with `LD_`, `DYLD_`, `GIT_`, `SSH_`, `TF_`, `TOFU_`, `PULUMI_`,
  `DUSTPAN_`, `OPENDUSTPAN_`, `RUNNER_` or `BASH_FUNC_`. One function,
  `profile.CheckRunVariable`, holds the rule. The job start and the launcher call it.
  A value for a `TF_VAR_` variable goes into `exports.opentofu`.
- **A clash with a step.** A variable that `Step.Env` sets too fails the step before
  the tool starts. The error names the variable and the step.
- **Masks.** The launcher adds each of `Secrets` to the masker before it writes a
  file. The server sends each secret leaf, also a leaf that is only a part of a file.
  For a leaf with more than one line it sends each line of 4 or more bytes too. For
  each it adds the JSON-escaped form and the base64 form when they are different. The
  masker holds 256 values of at most 64 KiB. Above this, `OpenForJob` fails with
  `profile.ErrLimit`.
- **Short secrets.** The masker does not hide a value of 1 to 3 bytes. So
  `OpenForJob` refuses such a secret leaf in an export with `profile.ErrInvalid`,
  which names the path. An empty secret passes.
- **The values file.** The launcher writes `Values` to `profile.tfvars.json` with the
  code of the credential files: on the memory-backed volume, as the step user, with
  mode 0600. It adds `-var-file=<path>` directly after the subcommand when argument 1
  of the step is `plan`, `refresh`, `apply` with no plan file, or `destroy`, and
  argument 0 is `tofu`. The server marks the steps that take the file at the start
  (`protocol.Step.TakesValues`), so the launcher never guesses from a custom command.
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
| Job open | service | pins only, authority again, retraction again, the refusal table again, limits | `TestOpenForJob` |
| Files and variables | launcher | `CheckRunVariable` again, clash with the step, size, mask before write | `TestProfileDelivery` |

Each refusal after the session check writes one audit entry with the outcome
denied. No entry, log line or error holds a value.
