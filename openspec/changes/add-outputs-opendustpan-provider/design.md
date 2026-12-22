## Structure

- **One way to a value.** `outputsharesvc.BlockReader` calls the checker, reads the state that
  the checker decided on, and answers an `outputshare.Shared`, which only `Decision.Select`
  makes (`name-outputs-in-sharing-rules`). The adapter gets the `BlockReader` and not the port
  `outputshare.Outputs`. So no adapter can read an output with no check.
- **No path for a secret.** `outputshare.Outputs` answers no value for a secret output, and this
  change adds no port that does. So a mistake in the adapter cannot send one.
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

// internal/outputsharesvc
type BlockRequest struct {
	Caller     identity.Principal
	Producer   identity.Object // with its stable ID
	Attachment outputshare.AttachmentRef // zero for a direct open
}

// Read answers what the rules and the grants share of the latest state. It returns the
// errors of Reader.Read.
func (r *BlockReader) Read(ctx context.Context, in BlockRequest) (outputshare.Shared, error)

// Check decides the read as Read does and loads no value.
func (r *BlockReader) Check(ctx context.Context, in BlockRequest) error
```

The change of the provider port is a proposal until the open question has an answer:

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
	Path   []string // for example ["core", "vpc_id"]
	Secret bool     // for the adapters of an external store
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
| `units.<key>.outputs` | 1 to 100 names of outputs, each at most 256 bytes and each one time. |

Stored schema, both dialects, table `profile_revision_units`: `namespace_id`,
`profile_id`, `number`, `block`, `unit_key`, `tool`, `unit_id`, all text except `number`
(integer). Primary key: the first five columns. Foreign key: the revision. No foreign key
to the unit: a purge of the source unit must not change a revision, and the next open
fails with `ErrRemoteNotFound`. The table is in `backup.Tables` and in the portable spec.

Errors of a block:

| Cause | Class of the block error |
| --- | --- |
| No sharing rule, or no rule that shares the output | `identity.ErrDenied` |
| The authority lacks `unit:read-outputs` | `profile.ErrAttachmentAuthority` |
| The caller of a direct open lacks it | `identity.ErrDenied` |
| The unit is gone, or it has another ID, no state, or no such output | `provider.ErrRemoteNotFound` |
| The output is secret, or holds a secret inside an object | `profile.ErrInvalid`: "output \"db_password\" of opentofu:acme/network is secret; outputs/opendustpan does not support a secret output yet" |
| The client encrypted the state | `profile.ErrInvalid`, with the reason |
| A new state during the read, two times | `provider.ErrUnavailable` |
| A result of more than 1 MiB | `provider.ErrTooLarge` |

`provider.BlockError` keeps only the classes of the port. So the port must also pass
`identity.ErrDenied` and `profile.ErrAttachmentAuthority`. This is a part of the open question.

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
stored spec says that its ref is not protected. The error names the block. The tool never
gets an empty value. A later change can add a flag only with a new
decision, because ADR 413 puts the flag on two other kinds.

## Layers

| Input | Layer | Guard | Hostile test |
| --- | --- | --- | --- |
| Block text | parser | names, limits, one namespace, no expression in `unit`, no flag | `TestUnitOutputsInputs` |
| Save | service | the author holds `unit:read-outputs` on the source; an unknown unit and a hidden unit give one answer | `TestSaveUnitOutputs` |
| Stored revision | store | the unit ID belongs to the namespace of the fence | `profiletest` hostile rows |
| Job start | profile service | the rule and the authority, with no value | `TestFixForUnitOutputs` |
| Read by a job | checker, sharing rule alone | the authority holds the action, and no rule, a rule of another consumer, or a rule that does not share the output denies | `TestCheckAttachmentRule` |
| Read by a job | checker, authority alone | a rule names all, and an authority that is disabled or lacks the action denies, also when the starter holds it | `TestCheckAttachmentAuthority` |
| Block reference | checker | another attachment, revision, block, job or producer denies | `TestCheckAttachmentReference` |
| Job of an untrusted ref | adapter | refuses with no read | `TestUnitOutputsUntrusted` |
| Result | adapter | a secret output, a nested secret, the size | `TestUnitOutputsResult` |

Each check stays when another layer has the same check, with a comment that says so.
