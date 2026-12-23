package job

import (
	"fmt"
	"maps"
	"regexp"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
)

// The limits of the time limit of a phase.
const (
	MinPhaseTimeout = time.Minute
	MaxPhaseTimeout = 24 * time.Hour
)

// maxProfileIDLength bounds the profile ID of an origin.
const maxProfileIDLength = 64

// ExecutionSource names what gave a value of the execution settings of a job.
type ExecutionSource string

// The sources of the execution settings.
const (
	// SourceDefault is the default of the tool.
	SourceDefault ExecutionSource = "default"
	// SourceProfile is the execution block of one revision of a profile.
	SourceProfile ExecutionSource = "profile"
)

// Origin tells where a value of the execution settings came from. The zero value is not
// valid: DefaultOrigin and ProfileOrigin make one.
type Origin struct {
	Source ExecutionSource
	// ProfileID is the stable ID of the profile, and Revision the revision that the start
	// read. Both are set for SourceProfile only.
	ProfileID string
	Revision  int
	// Digest is the SHA-256 digest of the block, as "sha256:" and 64 hexadecimal digits.
	// It is set for SourceProfile only.
	Digest string
}

// DefaultOrigin returns the origin of a value that the tool gives.
func DefaultOrigin() Origin {
	return Origin{Source: SourceDefault, ProfileID: "", Revision: 0, Digest: ""}
}

// ProfileOrigin returns the origin of a value of the block with digest in revision of the
// profile with the ID profileID.
func ProfileOrigin(profileID string, revision int, digest string) Origin {
	return Origin{Source: SourceProfile, ProfileID: profileID, Revision: revision, Digest: digest}
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// validate returns an error that wraps ErrInvalid for an origin that no start makes. The
// error never holds a value of the origin.
func (o Origin) validate() error {
	switch o.Source {
	case SourceDefault:
		if o != DefaultOrigin() {
			return fmt.Errorf("%w: a default of the tool names a profile", ErrInvalid)
		}
	case SourceProfile:
		if !ident.ValidSlug(o.ProfileID, maxProfileIDLength) || o.Revision < 1 || !digestPattern.MatchString(o.Digest) {
			return fmt.Errorf("%w: a value of a profile needs its ID, its revision and its digest", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: unknown source of the execution settings", ErrInvalid)
	}

	return nil
}

// Execution is the evidence of the execution settings of a runner job: where its steps and
// its time limits came from. Each value has its own origin, because a block that names
// only the time limits leaves the steps to the tool. NewExecution makes one. The zero
// value stands for the defaults of the tool.
type Execution struct {
	steps          Origin
	timeouts       map[PhaseKind]time.Duration
	timeoutsOrigin Origin
}

// NewExecution returns the evidence of steps that came from stepsOrigin, and of the time
// limits timeouts that came from timeoutsOrigin. It returns an error that wraps
// ErrInvalid for an origin that is not valid, for a time limit of another phase than
// PhasePlan and PhaseApply, for one outside MinPhaseTimeout and MaxPhaseTimeout, and for
// an origin of the time limits that does not agree with their number: only SourceDefault
// has none.
func NewExecution(
	stepsOrigin Origin, timeouts map[PhaseKind]time.Duration, timeoutsOrigin Origin,
) (Execution, error) {
	for _, o := range []Origin{stepsOrigin, timeoutsOrigin} {
		if err := o.validate(); err != nil {
			return Execution{}, err
		}
	}

	if (len(timeouts) == 0) != (timeoutsOrigin.Source == SourceDefault) {
		return Execution{}, fmt.Errorf("%w: the origin of the time limits does not agree with their number", ErrInvalid)
	}

	for phase, d := range timeouts {
		if phase != PhasePlan && phase != PhaseApply {
			return Execution{}, fmt.Errorf("%w: a time limit is for a phase that has no steps", ErrInvalid)
		}

		if d < MinPhaseTimeout || d > MaxPhaseTimeout {
			return Execution{}, fmt.Errorf("%w: the time limit of the phase %s is not from %v to %v", ErrInvalid,
				phase, MinPhaseTimeout, MaxPhaseTimeout)
		}
	}

	return Execution{steps: stepsOrigin, timeouts: maps.Clone(timeouts), timeoutsOrigin: timeoutsOrigin}, nil
}

// StepsOrigin returns where the steps came from.
func (e *Execution) StepsOrigin() Origin { return orDefaultOrigin(e.steps) }

// TimeoutsOrigin returns where the time limits came from.
func (e *Execution) TimeoutsOrigin() Origin { return orDefaultOrigin(e.timeoutsOrigin) }

// Timeouts returns a copy of the time limits. A phase that is not in the map has none.
func (e *Execution) Timeouts() map[PhaseKind]time.Duration { return maps.Clone(e.timeouts) }

// Timeout returns the time limit of the steps of phase, or zero for none.
func (e *Execution) Timeout(phase PhaseKind) time.Duration { return e.timeouts[phase] }

func orDefaultOrigin(o Origin) Origin {
	if o.Source == "" {
		return DefaultOrigin()
	}

	return o
}

// WithExecution returns a copy of s with the evidence e.
func (s *Spec) WithExecution(e Execution) Spec {
	out := *s
	out.execution = nil

	if e.steps.Source != "" || e.timeoutsOrigin.Source != "" {
		out.execution = &e
	}

	return out
}

// Execution returns the evidence of the execution settings of the job.
func (s *Spec) Execution() Execution {
	if s.execution == nil {
		return Execution{steps: DefaultOrigin(), timeouts: nil, timeoutsOrigin: DefaultOrigin()}
	}

	return *s.execution
}
