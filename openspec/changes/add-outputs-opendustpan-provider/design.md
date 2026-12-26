## Structure

- **One way to a value.** `outputsharesvc.Reader` loads the outputs, runs the final check of the
  `Checker` with the names that it loaded, and answers only the outputs that the decision shares
  (`name-outputs-in-sharing-rules`). The adapter gets this reader and not the port
  `outputshare.Outputs`. So no adapter can read an output with no check.
- **No path for a secret.** `outputshare.Outputs` answers no value for a secret output, and this
  change adds no port that does. So a mistake in the adapter cannot send one.
- **The `Checker` decides, from a reference.** As ADR 273 decision 5 says, the caller gives only
  `ReadRequest.Attachment`, and the `Checker` reads the attachment, the producer and the authority
  through the port `Attachments`. One thing differs: the open comes before the server makes the job
  token. So the caller passes the claim of the job session, which the credentials route
  checked, and the `Checker` reads the live job from it. No caller names a job (ADR 451).
- **The ID and not the name.** The open reads the stored ID of the unit. It never looks up
  the text of `unit`.

## Contract

```go
// pkg/profile: one source unit of one block, resolved by the save.
type UnitRead struct {
	Block string          // the name of the block
	Key   string          // the key under with.units
	Unit  identity.Object // with its stable ID; the name is that of the save, for people only
}

// Revision gets Units []UnitRead, in the order of the block and the key.

// unitResolver finds a unit for a save and for a rollback (profile.WithUnits). The service checks
// unit:read-outputs of the author itself, with its Authorizer.
type unitResolver interface {
	// Unit answers the live unit of ref with its stable ID. ErrUnknownObject for a
	// reference that no unit has.
	Unit(ctx context.Context, ref identity.Object) (identity.Object, error)
	// StoredUnit answers the unit of a stored source by its namespace, tool and stable ID, under
	// its name of now, for a rollback. It also finds a deleted unit, because a restore brings it
	// back with its ID. ErrUnknownObject only after the purge.
	StoredUnit(ctx context.Context, stored identity.Object) (identity.Object, error)
}

// Blocks runs provider blocks for the profile service. pkg/profile/provider imports
// pkg/profile, so the service cannot call the registry. The wiring gives this port over the
// registry. A nil port refuses each block with ErrProvider.
type Blocks interface {
	// CheckSource checks that p can read the outputs of the source units: for an attach and
	// a re-authorize. identity.ErrDenied, ErrUnknownObject.
	CheckSource(ctx context.Context, p identity.Principal, units []UnitRead) error
	// CheckStart decides the reads of a job that does not exist yet, and loads no value.
	// The errors are those of the table "Errors".
	CheckStart(ctx context.Context, in BlockStart) error
	// Run answers the outputs of each block, by the name of the block.
	Run(ctx context.Context, in BlockOpen) (map[string]map[string]any, error)
}

type BlockStart struct {
	Unit   identity.Object // the unit of the job, with its stable ID
	Blocks []PinnedBlock
}

type BlockOpen struct {
	Namespace    namespace.Name
	Claim        durable.Claim      // of the job session; zero for a direct open
	RefProtected bool               // from the stored spec of the job
	Principal    identity.Principal // for a direct open only
	Blocks       []PinnedBlock
}

// PinnedBlock is one block of a fixed revision. Attachment, Object and Authority are those of
// profile.Fixed, because a detach does not change a job that runs. They are zero for a direct open.
type PinnedBlock struct {
	Attachment AttachmentID
	Object     identity.Object
	Authority  string // the stable ID of a principal
	Profile    ID
	Revision   int
	Block      string
	Use        string         // the provider
	With       map[string]any // the evaluated inputs
	Timeout    time.Duration
	Units      []UnitRead
}

// pkg/outputshare
// Output gets HoldsSecret bool: the value has the marker of a secret inside an object or a
// list. The source of each tool sets it, because only the source knows its marker.
//
// ReadRequest gets Claim durable.Claim: the claim of the job session of a read by an attachment.
// A request with Attachment and Claim has a zero Caller, and is ReadByAttachment. The checker
// refuses with ErrInvalid each other mix of Attachment, Claim and Caller.

// JobClaims answers the job of a live claim. The runner store serves it.
type JobClaims interface {
	// JobOfClaim returns the ID of the job. ErrUnknownProducer for a claim that is not
	// live, for example after a takeover, and for a claim with no job.
	JobOfClaim(ctx context.Context, c durable.Claim) (string, error)
}

// The checker reads the job of the claim, and denies when the job is not live or runs another
// operation. It reads the facts of the audit entry from that job, because Caller is zero: the
// subject is the starter, as for each read by a job on main, and JobID is the ID of the job.
// PrincipalKind is empty, because the job does not hold the kind of its starter. The change
// "authority" names the principal whose grants decided. A claim with no live job has the fixed
// subject "unknown-job". The key of the denial limit is the operation of the claim, so one job
// never uses the budget of another job.

// internal/outputsharesvc
type AttachmentRead struct {
	Namespace namespace.Name
	Claim     durable.Claim // of the job session
	Ref       outputshare.AttachmentRef
	Producer  identity.Object // with its stable ID
}

// ReadForAttachment answers the shared outputs for the live job of the claim. It returns a
// *outputshare.DeniedError, ErrNoState, outputshare.ErrStateMoved,
// outputshare.ErrClientEncrypted, outputshare.ErrUnknownProducer.
func (r *Reader) ReadForAttachment(ctx context.Context, in AttachmentRead) (Result, error)

// Read stays, for a direct open: it reads with the grants of the principal.

type AttachmentStart struct {
	Unit      identity.Object // the unit of the job, with its stable ID
	Object    identity.Object // the object of the attachment
	Authority string
	Producer  identity.Object
}

// CheckAttachmentStart decides the read with the live rules and grants. It loads no value and
// writes no entry: the job start writes the entry of its refusal.
func (r *Reader) CheckAttachmentStart(ctx context.Context, in AttachmentStart) error
```

The checker gets the port `profile.Authorities` of `open-profiles-in-runner-jobs`, which answers the
live principal of an authority. A checker with no such port refuses each read by an attachment.

The profile service fills `BlockOpen` from the stored job: `OpenForJob` has the namespace and the job,
and this change adds `RefProtected bool` to `JobOpen`, which the credentials route fills from the
stored job. A missing value is false, and the block refuses. This change also adds the claim
of the job session to `JobOpen`. The credentials route is the only code that fills it. The reader finds the present name of a producer by its stable ID, as it does for a read by
a job on main.

Which condition each entry point checks:

| Condition | Job start | Open by a job | Direct open |
| --- | --- | --- | --- |
| The job is stored and live | no job exists | yes | - |
| The spec of the job holds the attachment, the revision and the block | `FixForUnit` resolves them in the same call | yes, through `Attachments` | - |
| The object of the attachment covers the unit, and the block names the producer | yes | yes | - |
| The producer is in the namespace of the job | yes | yes | in the namespace of the profile |
| A sharing rule names the unit | yes | yes | - |
| A rule shares the output | no, it depends on the state | yes | - |
| `unit:read-outputs` | the authority | the authority | the caller |
| The source has a state, and the client did not encrypt it | yes | yes | yes |

A block that names the unit of the job itself needs no sharing rule, as a read with a job token on
main. The authority still needs the action.

The change of the provider port (lead, 2026-12-22). Each part only adds, so no adapter on main changes.

```go
// pkg/profile/provider
const (
	MaxDynamicOutputs  = 2000 // 20 units with 100 outputs each
	MaxOutputDepth     = 8    // of a path
	MaxOutputNameBytes = 256  // of each part of a path
)

// DynamicOutputs is optional. It is for an adapter whose outputs depend on the inputs of the
// block. CheckDynamicResult uses the answer in place of Spec.Outputs. An adapter without it keeps
// Spec.Outputs.
type DynamicOutputs interface {
	// Outputs answers the outputs of a block with the inputs in. It calls no network.
	// profile.ErrInvalid.
	Outputs(in Value) ([]Output, error)
}

// Output is one declared value of the result, at Path. Path[0] is the name of the leaf in
// Result.Value, and the other parts are keys of the maps below it.
type Output struct {
	Path   []string // for example ["core", "vpc_id"]
	Secret bool
}

// CheckDeclared validates the answer of Outputs. CheckDynamicResult validates a result
// against it.

// Request and Block get Origin, which the open fills. An adapter that needs it refuses the zero value.
type Origin struct {
	Claim        durable.Claim      // of the job session; zero for a direct open
	RefProtected bool               // from the stored spec
	Principal    identity.Principal // for a direct open only
	Attachment   outputshare.AttachmentRef
	Units        []SourceUnit // of this block
}

// SourceUnit has no name of a block, so a unit cannot belong to another block.
type SourceUnit struct {
	Key  string
	Unit identity.Object // with its stable ID
}
```

The runtime checks the declared outputs before it opens the first block. Each of these is
`profile.ErrInvalid`: no output, a number, a depth or a name above its limit, an empty name, a name that is
not UTF-8 or has a hidden character, two outputs with one path, an output below another one, and two
outputs below one leaf with different secret marks, because a leaf has one mark.

`CheckDynamicResult` then refuses with `ErrAdapter`:

- a declared output that is missing from the result
- a value in the result that no output declares, at each depth. The value of a declared output can be an
  object. The check does not look below the path of a declared output.
- a leaf with a secret mark where the declaration has none, and a leaf with no mark where the
  declaration has one.

The error names no value. So a secret that the declaration does not expect ends in an error, and nobody
gets it.

Only the open fills `Origin`, from the stored job, and never from an input of the block. `Units` holds the units
of this block only. Each adapter gets a copy. An adapter that needs `Origin` refuses the zero
value with `profile.ErrMissingDependency`. The other adapters ignore it. The runtime refuses with
`profile.ErrInvalid` an origin that is of a job and of a principal, or of neither, and one whose
attachment names another block or that has a unit with no stable ID or a key that repeats.

`BlockError` keeps only the classes of the port today. It must also pass the classes of the table
"Errors": `identity.ErrDenied`, `profile.ErrAttachmentAuthority`, `job.ErrSecretsWithheld`,
`profile.ErrOutputNotShared` and `profile.ErrSecretOutput`. The second and the third come from
`open-profiles-in-runner-jobs`, so this part waits for the code of that change.
`profile.ErrAttachmentAuthority` wraps `identity.ErrDenied`, and `BlockError` keeps the first class that
matches. So the authority comes before the denial in the list. The text rule of the port holds
for each class: no value, no secret input, and no name of a unit that the reader cannot see.

Inputs of the block:

| Input | Rule |
| --- | --- |
| `units` | A map of 1 to 20 keys. A key matches `^[A-Za-z_][A-Za-z0-9_]{0,63}$`. |
| `units.<key>.unit` | `<tool>:<namespace>/<name>`. The namespace is that of the profile. Plain text: an expression is refused, because the save must resolve it. |
| `units.<key>.outputs` | 1 to 100 names of outputs, each at most 256 bytes and each one time. |

Stored schema, both dialects, table `profile_revision_units`: `namespace_id`,
`profile_id`, `number`, `block`, `unit_key`, `tool`, `unit_id`, `unit_name`, all text except `number`
(integer). `unit_name` is the name at the save. Only messages use it, for example when the source is gone. Primary key: the first five columns. Foreign key: the revision. No foreign key
to the unit: a purge of the source unit must not change a revision, and the next open
fails. The table is in `backup.Tables` and in the portable spec.

A save and a create resolve each name. **A rollback copies the stored IDs** of the revision that it
brings back, and resolves no name. So a rollback never binds a profile to another unit that has the
old name. It checks the author on each source that exists, and skips a source that is gone: there is
nothing to read, and the next open names it. A person who wants the new unit saves the profile.
A rollback refuses a revision whose stored sources are not those of the keys in its text, with 400
`profile.invalid`: a server before this change saved it and checked no source.

A rollback answers 403 also for a source that the person cannot see. The text of the profile already
names it. A save answers 404 there, and writes the same denied entry as for a unit that does not exist.

## Errors

The status is that of the save, the attach, the job start or the direct open. An open inside a job
has no HTTP answer to a person: the step fails, and the job log has the message.

| Cause | Sentinel | Status and code | Save, attach | Start | Open |
| --- | --- | --- | --- | --- | --- |
| An input that is not valid, a unit of another namespace, or a flag on the block | `profile.ErrInvalid` | 400 `profile.invalid` | yes | | |
| No such unit, or a unit that the caller cannot see | `profile.ErrUnknownObject` | 404 `profile.object-not-found` | yes | | |
| The caller sees the unit and lacks `unit:read-outputs` | `identity.ErrDenied` | 403 `access.denied` | yes | | direct |
| The authority is not live or lacks `unit:read-outputs` | `profile.ErrAttachmentAuthority` | 403 `profile.attachment-authority` | | yes | yes |
| No sharing rule names the unit of the job | `profile.ErrOutputNotShared`, new | 409 `profile.output-not-shared` | | yes | yes |
| The source is gone or has no state | `provider.ErrRemoteNotFound` | 422 `profile.provider` | | yes | yes |
| The output is not in the shared outputs | `profile.ErrOutputNotShared` | 409 `profile.output-not-shared` | | | yes |
| A shared output is secret or holds a secret | `profile.ErrSecretOutput`, new | 422 `profile.secret-output` | | | yes |
| The client encrypted the state | `provider.ErrRemoteNotFound`, with the reason | 422 `profile.provider` | | yes | yes |
| A new state during the read, two times | `provider.ErrUnavailable` | 503 `profile.provider-unavailable` | | | yes |
| A result of more than 1 MiB | `provider.ErrTooLarge` | 422 `profile.limit` | | | yes |
| A stored spec with a ref that is not protected | `job.ErrSecretsWithheld` | 409 `job.secrets-withheld` | | | yes |

**One message for an output that is missing.** The reader answers only the shared outputs. So the
adapter does not know if an output does not exist, is not shared, or is a secret that no rule names,
and it does not tell a job more than the outputs route does. The message gives the three causes:
"block network: opentofu:acme/network does not share output db_password with this unit. The output does
not exist, no sharing rule shares it, or it is secret. This provider reads plain outputs only."

**A direct open** has no unit and no rule, and the caller can read the outputs. So a missing output gives
`provider.ErrRemoteNotFound` with the message "opentofu:acme/network has no output db_password".

**A secret output.** The adapter knows it only when a rule names it as a secret, or for a direct open.
Then the message is: "block network: output db_password of opentofu:acme/network is secret.
outputs/opendustpan does not support a secret output yet."

The refusal of each provider block in the table "Refusals at job start" of
`open-profiles-in-runner-jobs` stays for each other provider. For a block of this provider, the rows
of this table replace it.

## Order of one read

1. The reader checks the conditions of the table and reads the ID of the latest state.
2. It loads the outputs of that state.
3. It checks again, with the names that it loaded. A rule or a grant that somebody removed or
   narrowed during step 2 counts here.
4. The final check writes the audit entry. When the write fails, the open answers no value.

**A claim that ends during the open** (ADR 451 decision 4). The server checks the claim and its job again
after the open. When one of them is not live, no value leaves the server. The issue of the job token makes
this check. A renewal of credentials issues no job token, so it makes the check itself.

A Pulumi source is pinned to one completed checkpoint, so it never moves. A workspace state that moved before step 4 starts the read again one time. It is not a denial: it writes no denied
entry and does not count toward the limit.

## Audit

- An allowed open by a job writes one entry for each source unit of a block. It names the source unit
  with its ID, the state ID, the outputs of the answer, the rules that gave them, the unit of the job,
  the job, the attachment and the authority. When a later part of the open fails, the entry stays: it
  says that the server read the outputs, and the entry of the open says that it failed.
- An allowed direct open writes no entry for a source unit, as each read by a principal on main. The
  entry of the open itself names the source units with their IDs, the state IDs and the outputs.
- A denied open writes a denied entry with the check that denied. The limit on denied reads of
  `output-sharing` applies, with the operation of the claim as its key. Above the limit the open still fails, and no
  entry is written.
- An allowed check at the job start writes no entry, because it reads no output. A denied one gives
  the denied entry of the job start.
- No entry holds a value.

## A run of an untrusted ref

An outputs block has no flag, and a document that sets one on it is refused. Two layers refuse the
run. The start refuses a ref that is not protected, with the error of
`open-profiles-in-runner-jobs`, which names the ref. The adapter reads the stored spec and refuses too,
with an error that names the block. The tool never gets an empty value. When a later change adds the
value `read` of `reviewRequestPlans.profiles`, the start lets such a job pass, and the adapter still
refuses the block.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Block text | parser | names, limits, one namespace, no expression in `unit`, no flag | `TestUnitOutputsInputs` |
| Save | service | the author holds `unit:read-outputs` on the source; an unknown unit and a hidden unit give one answer | `TestSaveUnitOutputs` |
| Attach, re-authorize | service | the caller holds `unit:read-outputs` on each source, also of an imported profile | `TestAttachUnitOutputs` |
| Stored revision | store | the unit ID belongs to the namespace of the fence and to the tool, also for a deleted unit | `profiletest` hostile rows |
| Job start | reader | the rule and the authority, with no value | `TestAttachmentStart` |
| Read by a job | reader, sharing rule alone | the authority holds the action, and no rule, a rule of another consumer, or a rule that does not share the output denies | `TestAttachmentReadRule` |
| Read by a job | reader, authority alone | a rule names all, and an authority that is disabled or lacks the action denies, also when the starter holds it | `TestAttachmentReadAuthority` |
| Block reference | reader | another attachment, revision, block, job or producer, and a job that ended, deny | `TestAttachmentReadReference` |
| Claim of the session | reader | a claim after a takeover, an ended job, and a job that runs another operation deny, with no help from the route | `TestAttachmentReadClaim` |
| Job of an untrusted ref | adapter | refuses with no read | `TestUnitOutputsUntrusted` |
| Result | adapter | a secret output, a nested secret, the size | `TestUnitOutputsResult` |

Each check stays when another layer has the same check, with a comment that says so.
