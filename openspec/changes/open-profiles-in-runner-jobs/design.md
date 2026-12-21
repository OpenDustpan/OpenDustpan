## Structure

- An attachment is a value with unexported fields. Only `profile.NewAttachment`
  makes one, and it checks the ID, the object kind, the stable IDs, the tag and the
  position. So a store never gets an attachment with a name in place of an ID.
- The job spec holds `job.ProfilePin` values. Only the planner makes them, and
  `OpenForJob` takes pins and never a name or a tag. So a job open cannot read a
  revision that the spec did not fix.
- `OpenForJob` takes no `Actor`. It reads the authority from the attachment row. So
  no caller can open for a job with the grants of another principal.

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
	// ErrInvalid for an object that is not a unit with a stable ID.
	AttachmentsFor(ctx context.Context, unit identity.Object) ([]Attachment, error)
	// Reauthorize: sets the authority when the version is version.
	// ErrConflict, ErrNotFound, namespace.ErrFenced.
	Reauthorize(ctx context.Context, ns namespace.Name, id AttachmentID, version int,
		authority string, fence namespace.Fence, e []audit.Entry) (Attachment, error)
	// Detach: ErrNotFound, ErrConflict for another version, namespace.ErrFenced.
	Detach(ctx context.Context, ns namespace.Name, id AttachmentID, version int,
		fence namespace.Fence, e []audit.Entry) error
}

const MaxAttachmentsPerObject = 20

var ErrUnknownObject, ErrAttachmentAuthority error // the second wraps identity.ErrDenied

// pkg/job
type ProfilePin struct {
	Attachment string
	Profile    string // stable profile ID
	Name       string // the name at the start, for people only
	Revision   int
	Reads      []ProfileRead // each profile that it imports or reads: ID and revision
}

type ProfileRead struct {
	Profile  string
	Revision int
}

// Spec.Profiles []ProfilePin replaces Spec.Profile string.
var ErrSecretsWithheld error
```

Routes, under `/api/dustpan/v1/namespaces/{namespace}`:

| Method and path | Actions | Answer |
| --- | --- | --- |
| `GET /profile-attachments` | `profile:read` on the namespace | 200, `{"items": [...], "nextPageToken": ""}`. Filters `profile` and `unit`. `pageSize` 1 to 100. |
| `POST /profile-attachments` | `profile:attach` and `profile:open` on the profile, `unit:manage` on the object | 201 and `ETag`. Takes `Idempotency-Key`. |
| `GET /profile-attachments/{attachment}` | `profile:read` on the profile | 200 and `ETag` |
| `DELETE /profile-attachments/{attachment}` | `profile:attach` on the profile, `unit:manage` on the object | 204. Needs `If-Match`. |
| `POST /profile-attachments/{attachment}/reauthorize` | as `POST` | 200 and `ETag`. Needs `If-Match`. |

Request of `POST`:

```json
{"profile": "payments/aws-prod",
 "object": {"kind": "unit", "id": "<unit ID>"},
 "tag": "latest", "position": 1}
```

`kind` is `namespace`, `collection` or `unit`. `id` is absent for `namespace`.
The answer adds `id`, `profileID`, `authority` (`id` and `subject`), `createdBy`
and `createdAt` (RFC 3339). A missing `If-Match` answers 428, a stale one 412.

Error codes: `profile.not-found`, `profile.conflict`, `profile.limit`,
`profile.invalid`, `profile.attachment-authority` (409), `job.secrets-withheld`
(409).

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

Runner protocol, `CredentialsResponse`:

```go
Variables []CredentialVariable `json:"variables,omitempty"` // name, value; never a secret
Values    json.RawMessage      `json:"values,omitempty"`    // exports.opentofu as one JSON object
Secrets   [][]byte             `json:"secrets,omitempty"`   // each secret text in Values, for the masker
```

The launcher writes `Values` to `profile.tfvars.json` in the step directory and
adds `-var-file=<path>` to an OpenTofu `plan`, `apply` with no plan file,
`refresh` or `destroy`. An `apply` of a saved plan gets no flag, because the plan
holds the values. `runner.AssignmentVersion` rises by 1, so an older launcher
refuses the assignment and never runs a tool with no profile.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Attach body | handler | strict decode, kind allowlist, ID and tag rules | `TestAttachHostile` |
| Attach | service | the three actions, `profile:open` on each import | `TestAttachAuthority` |
| Attach | store | the stable IDs live in the namespace of the fence | `attachmenttest` hostile table |
| Job start | planner | protected ref, authority, retracted revision | `TestPlanProfiles` |
| Credentials request | runner API | a tool step of the live phase only | `TestCredentialsProfileHostile` |
| Job open | service | pins of the spec only, authority again, size limits | `TestOpenForJob` |
| Files and variables | launcher | name allowlist, no reserved variable, no newline, mask before write | `TestProfileDelivery` |

Each refusal after the session check writes one audit entry with the outcome
denied. No entry, log line or error holds a value.
