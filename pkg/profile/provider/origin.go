package provider

import (
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Origin says for whom an open runs one block. Only the open fills it, from the
// stored job or from the principal of a direct open, and never from an input of
// the block. The zero value names nobody: an adapter that needs an origin refuses
// it with profile.ErrMissingDependency, and each other adapter ignores it.
type Origin struct {
	// Claim is the claim of the session of the job. It is zero for a direct open.
	Claim durable.Claim
	// Principal is the caller of a direct open. It is zero for an open by a job.
	Principal identity.Principal
	// Attachment names the attachment through which the job reached the block. It is
	// zero for a direct open.
	Attachment outputshare.AttachmentRef
	// Units are the source units of this block only.
	Units []SourceUnit
	// RefProtected says that the job runs the code of a protected ref. It comes from
	// the stored spec of the job, and is false for a direct open.
	RefProtected bool
}

// SourceUnit is one unit that a block reads.
type SourceUnit struct {
	// Key names the unit in the inputs of the block.
	Key string
	// Unit is the unit with its stable ID. Its name is for people only.
	Unit identity.Object
}

// noOrigin returns the zero value.
func noOrigin() Origin {
	var o Origin

	return o
}

// IsZero reports whether o names nobody and no unit.
func (o *Origin) IsZero() bool {
	return !o.ofJob() && o.Principal == zeroPrincipal() && len(o.Units) == 0
}

// ofJob reports whether a field of o that only a job has is set.
func (o *Origin) ofJob() bool {
	return o.Claim.Operation != "" || o.Claim.Owner != "" || o.Claim.Token != 0 || !o.Claim.ExpiresAt.IsZero() ||
		!o.Attachment.IsZero() || o.RefProtected
}

func zeroPrincipal() identity.Principal {
	var p identity.Principal

	return p
}

// check validates the origin of the block called name. An origin that is not zero
// is of a job, with its claim and its attachment, or of a principal, and never of
// both. The attachment names the block. Each unit has a key of its own and a stable
// ID. The errors wrap profile.ErrInvalid.
func (o *Origin) check(name string) error {
	if o.IsZero() {
		return nil
	}

	direct := o.Principal != zeroPrincipal()

	switch {
	case direct == o.ofJob():
		return fmt.Errorf("%w: the origin of a block is one job or one principal", profile.ErrInvalid)
	case direct && o.Principal.Subject == "":
		return fmt.Errorf("%w: the principal of the origin has no subject", profile.ErrInvalid)
	case !direct && (o.Claim.Operation == "" || o.Claim.Token <= 0):
		return fmt.Errorf("%w: the origin of a job has no claim", profile.ErrInvalid)
	}

	if !direct {
		if err := o.Attachment.Validate(); err != nil {
			return fmt.Errorf("%w: the origin of a job has no valid attachment", profile.ErrInvalid)
		}

		if o.Attachment.Block != name {
			return fmt.Errorf("%w: the attachment of the origin names another block", profile.ErrInvalid)
		}
	}

	return checkUnits(o.Units)
}

// checkUnits validates the source units of an origin. The adapter reads each unit by its
// stable ID, so a unit with a name only is refused.
func checkUnits(units []SourceUnit) error {
	keys := make(map[string]bool, len(units))

	for i := range units {
		u := &units[i]
		if u.Key == "" || keys[u.Key] {
			return fmt.Errorf("%w: the key of source unit %d is empty or repeats", profile.ErrInvalid, i)
		}

		// Only a unit has a unit ID, so this also refuses each other object.
		if u.Unit.UnitID() == "" {
			return fmt.Errorf("%w: source unit %d is no unit with a stable ID", profile.ErrInvalid, i)
		}

		keys[u.Key] = true
	}

	return nil
}

// clone returns a copy of o that shares no memory with it.
func (o *Origin) clone() Origin {
	out := *o
	out.Units = slices.Clone(o.Units)

	return out
}
