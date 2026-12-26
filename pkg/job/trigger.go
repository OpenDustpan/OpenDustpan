package job

import (
	"fmt"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Bounds of a TriggerRef.
const (
	// MaxTriggerIDBytes is the longest trigger ID.
	MaxTriggerIDBytes = 64
	// MaxTriggerSaverBytes is the longest subject of a saver.
	MaxTriggerSaverBytes = 255
)

// TriggerRef names the run trigger that started a job, and its last saver at
// the time of the start. The job keeps this reference for audit entries
// and output reads. The saver does not identify the service of a follows job.
type TriggerRef struct {
	// ID is the ID of the trigger. It has 1 to MaxTriggerIDBytes characters
	// from a-z, 0-9, "-" and "_".
	ID string
	// Saver is the subject of the last saver of the trigger at the start.
	Saver string
}

// Validate returns an error that wraps ErrInvalid when r is not valid.
// Defense in depth: the trigger package checks the same values, and this check
// stays so that a caller of the job service cannot put a value into the audit
// entry or the record of a job that the trigger rules refuse.
func (r *TriggerRef) Validate() error {
	err := r.validateID()
	if err != nil {
		return err
	}

	switch {
	case r.Saver == "" || len(r.Saver) > MaxTriggerSaverBytes:
		return fmt.Errorf("%w: the saver of a trigger has 1 to %d bytes", ErrInvalid, MaxTriggerSaverBytes)
	case !utf8.ValidString(r.Saver) || ident.HasHidden(r.Saver):
		return fmt.Errorf("%w: the saver of a trigger has a byte that is not allowed", ErrInvalid)
	case identity.IsNamespaceServiceSubject(r.Saver):
		return fmt.Errorf("%w: a reserved subject cannot be the saver of a trigger", ErrInvalid)
	default:
		return nil
	}
}

// validateID checks the trigger ID of r.
func (r *TriggerRef) validateID() error {
	if r.ID == "" || len(r.ID) > MaxTriggerIDBytes {
		return fmt.Errorf("%w: a trigger ID has 1 to %d characters", ErrInvalid, MaxTriggerIDBytes)
	}

	for i := range len(r.ID) {
		c := r.ID[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return fmt.Errorf("%w: a trigger ID has a byte that is not in a-z, 0-9, \"-\" or \"_\"", ErrInvalid)
		}
	}

	return nil
}

// checkTrigger permits only manual fires through the generic start methods.
func checkTrigger(a Actor, source SourceKind, ref *TriggerRef, f *followsAdmission) error {
	if f != nil {
		if source != SourceTrigger || f.Read == nil || f.WithoutRequestCache == nil {
			return identity.ErrDenied
		}
		return nil
	}

	// Defense in depth: the principal API refuses this subject, and the
	// Authorizer denies it every action. A principal with a reserved subject
	// gets no start here either, whatever its credential.
	if identity.IsNamespaceServiceSubject(a.Principal.Subject) {
		return fmt.Errorf("%w: the subject is reserved", identity.ErrDenied)
	}

	if source == SourceTrigger {
		return fmt.Errorf("%w: an automatic trigger requires server admission", ErrInvalid)
	}
	if ref == nil {
		return nil
	}

	err := ref.Validate()
	if err != nil {
		return err
	}

	return checkManualSource(a, source)
}

// checkManualSource checks the source kind and the agent of a manual fire.
func checkManualSource(a Actor, source SourceKind) error {
	switch {
	case source != SourceAPI:
		return fmt.Errorf("%w: a manual start by a trigger has the source api", ErrInvalid)
	case !a.Agent.IsZero():
		// Defense in depth: Start refuses the source kind api for an agent
		// before it checks the trigger; this check stays so that a new
		// caller cannot skip it.
		return fmt.Errorf("%w: an agent cannot fire a trigger", ErrAgentDenied)
	default:
		return nil
	}
}
