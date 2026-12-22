## Structure

- **The text gives the marks.** `outputs` and `secretOutputs` are two lists. So the save,
  the job start and the open know which leaf is secret before they read a state. The mark
  never depends on a state that can change. An output of `outputs` that is secret in the
  state fails the block. No value goes out, not even the mark of its content.
- **One way to a value.** `outputsharesvc.BlockReader` is the only code that calls
  `outputshare.SecretOutputs`. Its method takes a request, calls the checker, and then
  reads the values of the state that the checker decided on. The adapter gets the
  `BlockReader`, never the port. So no adapter can read a value with no check.
- **`outputshare.Grant` has unexported fields.** Only the checker makes one. It holds the
  producer, the state ID and the names of the secret outputs. `SecretOutputs` takes a
  `Grant` and no unit reference, so a caller cannot ask for an output that the checker did
  not allow. The depguard configuration keeps the port out of `internal/api`.
- **The ID and not the name.** The open reads the stored ID of the unit. It never looks up
  the text of `unit`.

## Contract

```go
// pkg/profile: one source unit of one block, resolved by the save.
type UnitRead struct {
	Block string          // the name of the block
	Key   string          // the key under with.units
	Unit  identity.Object // with its stable ID
}

// Revision gets Units []UnitRead, in the order of the block and the key.

// UnitResolver finds a unit for a save.
type UnitResolver interface {
	// ResolveUnit answers the unit of ns with its stable ID. ErrUnknownObject for a
	// reference that no unit has and for a unit of another namespace.
	ResolveUnit(ctx context.Context, ns namespace.Name, reference string) (identity.Object, error)
}

// pkg/outputshare
type ReadRequest struct {
	// The fields of main, and in place of Secrets bool:
	SecretNames []string // each secret output that the read asks for
}

// Grant is an allowed read of one state. Only the checker makes one.
type Grant struct{ /* unexported */ }

func (g Grant) Producer() identity.Object
func (g Grant) StateID() string
func (g Grant) SecretNames() []string

// SecretOutputs reads the values of secret root outputs. The store of each tool
// serves it.
type SecretOutputs interface {
	// SecretOutputs answers the plain JSON value of each name of g.SecretNames, from
	// the state g.StateID. It returns ErrInvalid for the zero Grant, ErrUnknownOutput
	// for a name that the state does not hold, and ErrStateMoved,
	// ErrUnknownProducer and ErrClientEncrypted as Outputs does.
	SecretOutputs(ctx context.Context, g Grant) (map[string]json.RawMessage, error)
}

var ErrUnknownOutput = errors.New("output not found in the state")
```

The change of the provider port is a proposal until open question 3 has an answer:

```go
// pkg/profile/provider
// DynamicOutputs is for an adapter whose outputs depend on the inputs of the block.
// CheckResult uses the answer in place of Spec.Outputs.
type DynamicOutputs interface {
	// Outputs answers the outputs of a block with the inputs in. It calls no network.
	// profile.ErrInvalid.
	Outputs(in Value) ([]Output, error)
}

// Output is one leaf of the result, at Path below the name of the block.
type Output struct {
	Path   []string // for example ["core", "db_password"]
	Secret bool
}

// Request gets Origin, which the open fills from the stored job. The zero value is a
// direct open.
type Origin struct {
	Caller     identity.Principal
	Attachment outputshare.AttachmentRef
	Units      []profile.UnitRead // of this block
}
```

Inputs of the block:

| Input | Rule |
| --- | --- |
| `units` | A map of 1 to 20 keys. A key matches `^[A-Za-z_][A-Za-z0-9_]{0,63}$`. |
| `units.<key>.unit` | `<tool>:<namespace>/<name>`. The namespace is that of the profile. Plain text: an expression is refused, because the save must resolve it. |
| `units.<key>.outputs` | Names of plain outputs. 0 to 100 names, each at most 256 bytes. |
| `units.<key>.secretOutputs` | Names of secret outputs, with the same limits. |

At least one name is in the two lists. A name occurs one time in both lists together. An
output of `secretOutputs` that is plain in the state keeps the secret mark.

Stored schema, both dialects, table `profile_revision_units`: `namespace_id`,
`profile_id`, `number`, `block`, `unit_key`, `tool`, `unit_id`, all text except `number`
(integer). Primary key: the first five columns. Foreign key: the revision. No foreign key
to the unit: a purge of the source unit must not change a revision, and the next open
fails with `ErrRemoteNotFound`. The table is in `backup.Tables` and in the portable spec.

Errors of a block:

| Cause | Class of the block error |
| --- | --- |
| No sharing rule, or a rule that does not name a secret output | `identity.ErrDenied` |
| The authority lacks `unit:read-outputs` or `unit:read-secrets` | `profile.ErrAttachmentAuthority` |
| The caller of a direct open lacks one of them | `identity.ErrDenied` |
| The unit is gone, or it has another ID, no state, or no such output | `provider.ErrRemoteNotFound` |
| A secret output in `outputs` | `profile.ErrInvalid` |
| The client encrypted the state | `profile.ErrInvalid`, with the reason |
| A new state during the read, two times | `provider.ErrUnavailable` |
| A result of more than 1 MiB | `provider.ErrTooLarge` |

`provider.BlockError` keeps only the classes of the port. So the port must also pass
`identity.ErrDenied` and `profile.ErrAttachmentAuthority`. This is a part of open question 3.

## Order of one read

1. The checker reads the job, the attachment, the rule, the grants and the latest state.
2. The reader loads the values of that state.
3. The checker decides again, with the same state ID. A rule or a grant that somebody
   removed during step 2 denies here, as for a read with a job token on main.
4. The audit entry is written. When the write fails, the open answers no value.

A job start does steps 1 and 3 with no value, so that a missing rule stops the job before a
runner takes it. The open in the job does each step again.

## Audit

One entry for each source unit of a block, in the namespace of the source. It names the
source unit with its ID, the state ID, the names of the outputs, the unit of the job, the
job, the attachment, the authority and the rule. A denial has the outcome denied and the check
that denied. No entry holds a value.

## A run of an untrusted ref

An outputs block has no flag, and a document that sets one on it is refused. The start of a
job refuses an unprotected ref before a provider runs. The adapter also refuses a job whose
stored spec says that its ref is not protected. A later change can add a flag only with a new
decision, because ADR 413 puts the flag on two other kinds.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Block text | parser | names, limits, one namespace, no expression in `unit`, no flag | `TestUnitOutputsInputs` |
| Save | service | the author holds each action on the source; an unknown unit and a hidden unit give one answer | `TestSaveUnitOutputs` |
| Stored revision | store | the unit ID belongs to the namespace of the fence | `profiletest` hostile rows |
| Job start | profile service | the rule and the authority, with no value | `TestFixForUnitOutputs` |
| Read by a job | checker, sharing rule alone | the authority holds each action, and no rule, a rule of another consumer, or a rule that does not name the secret denies | `TestCheckAttachmentRule` |
| Read by a job | checker, authority alone | a rule names all, and an authority that is disabled or lacks one action denies, also when the starter holds it | `TestCheckAttachmentAuthority` |
| Block reference | checker | another attachment, revision, block, job or producer denies | `TestCheckAttachmentReference` |
| Secret value | store of each tool | the zero grant, another state, a name outside the grant | `outputsharetest.RunSecretOutputs` |
| Job of an untrusted ref | adapter | refuses with no read | `TestUnitOutputsUntrusted` |
| Result | adapter | a secret output in the plain list, a nested secret, the size | `TestUnitOutputsResult` |

Each check stays when another layer has the same check, with a comment that says so.
