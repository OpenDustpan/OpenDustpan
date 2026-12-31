package codec

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// MergeRecord holds the identifiers of one locked version and its live claim.
// It takes no state bytes or output values.
type MergeRecord struct {
	Namespace                                                    namespace.Name
	WorkspaceID, Name, Version, Parent, Base, Claim, Job, Holder string
	At                                                           time.Time
	// NoState is set when the claim records that the workspace had no state, and
	// Base is then empty.
	NoState bool
}

// Entry refuses an incomplete trace before the transaction can commit.
// The locked workspace has no parent on the first commit.
func (m MergeRecord) Entry() (audit.Entry, error) {
	if (m.Base == "") != m.NoState || m.Claim == "" || m.Job == "" || m.Version == "" || m.WorkspaceID == "" ||
		m.Holder == "" {
		return audit.Entry{}, fmt.Errorf("%w: incomplete state merge", audit.ErrInvalidEntry)
	}
	obj, err := identity.UnitObject("opentofu", m.Namespace, m.Name)
	if err != nil {
		return audit.Entry{}, fmt.Errorf("merge workspace: %w", err)
	}
	var e audit.Entry
	e.At = m.At
	e.Namespace = m.Namespace
	e.Object = obj.String()
	e.ObjectID = m.WorkspaceID
	e.Subject = m.Holder
	e.JobID = m.Job
	e.Version = m.Version
	e.Kind = audit.KindChange
	e.Channel = audit.ChannelAPI
	e.Outcome = audit.OutcomeSuccess
	e.Action = string(identity.ActionUnitWrite)
	e.Reason = "merged"
	base := [2]string{"baseVersionID", m.Base}
	if m.NoState {
		base = [2]string{"noState", "true"}
	}
	for _, pair := range [][2]string{base, {"claimID", m.Claim}, {"parentVersionID", m.Parent}} {
		e.Changes = append(e.Changes, audit.Change{Key: pair[0], New: pair[1], Old: nil, Layer: "", TakesEffect: ""})
	}
	if err = e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("merge entry: %w", err)
	}
	return e, nil
}
