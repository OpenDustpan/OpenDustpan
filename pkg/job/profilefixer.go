package job

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrSecretsWithheld reports a start of a unit with an attached profile whose
// code nobody reviewed: the ref is not a protected branch, the location names a
// commit, or it is not in the repository of the unit. Such code could read the
// secrets of the profile, so no job starts.
// Code rule: docs/reference/code-rules.md lists it.
var ErrSecretsWithheld = errors.New("the server withholds the secrets of the profiles")

// profileFixer finds the profiles of a job at its start.
type profileFixer interface {
	// HasProfiles reports whether an attached profile covers the unit. It checks
	// no authority.
	HasProfiles(ctx context.Context, unit identity.Object) (bool, error)
	// CheckLocation returns ErrSecretsWithheld when the connection or the
	// repository of l is not that of the settings of the unit, or of the defaults
	// of its namespace. The error names the setting that differs. A unit whose
	// settings name no repository owns no location. It compares the stable ID of
	// the connection. A repository has no stored ID, so it compares the exact path.
	CheckLocation(ctx context.Context, unit identity.Object, l Location) error
	// FixProfiles returns the attached profiles of the unit at fixed revisions,
	// in merge order. It fails when a job could not open one of them. The error
	// names the attachment or the profile, and never a value.
	FixProfiles(ctx context.Context, unit identity.Object) ([]ProfilePin, error)
}

// checkUnitRules checks what covers the unit of the spec: the gates that this
// version cannot evaluate, and then the attached profiles.
func (s *service) checkUnitRules(ctx context.Context, unit identity.Object, req *StartRequest, spec *Spec) error {
	if err := s.checkGates(ctx, unit, spec); err != nil {
		return err
	}

	return fixProfiles(ctx, s.profiles, unit, req, spec)
}

// fixProfiles sets the pins of spec. It fails closed: when a profile covers the
// unit, the job starts with it or not at all, and never silently without it. A
// write-back job runs no tool, so it reads no profile.
func fixProfiles(ctx context.Context, port profileFixer, unit identity.Object, req *StartRequest, spec *Spec) error {
	// Defense in depth: fixServerFacts refuses the pins of the planner. This
	// line stays so that no path gives a job a pin that the port did not make.
	spec.Profiles = nil

	if spec.Executor != ExecutorRunner {
		return nil
	}

	covered, err := port.HasProfiles(ctx, unit)
	if err != nil {
		return fmt.Errorf("find the profiles of the unit: %w", err)
	}

	if !covered {
		return nil
	}

	if refErr := checkSecretRef(req, spec); refErr != nil {
		return refErr
	}

	if locErr := port.CheckLocation(ctx, unit, spec.Location); locErr != nil {
		return fmt.Errorf("check the code location of the job: %w", locErr)
	}

	pins, err := port.FixProfiles(ctx, unit)
	if err != nil {
		return fmt.Errorf("fix the profiles of the job: %w", err)
	}

	if err := CheckProfilePins(unit, pins); err != nil {
		return err
	}

	spec.Profiles = pins

	return nil
}

// checkSecretRef refuses a ref that is not a protected branch. A commit is
// never one: nobody reviewed it as part of a branch.
//
// Defense in depth: RefProtected is false for a commit too. The check of the
// revision stays so that a change of that rule never opens a profile for a
// commit. It reads the request and the planned location, so a planner that
// drops the revision changes nothing.
func checkSecretRef(req *StartRequest, spec *Spec) error {
	if spec.Location.Revision != "" || req.Location.Revision != "" {
		return fmt.Errorf("%w: the location names a commit, and a profile covers the unit: "+
			"start the job from a protected branch", ErrSecretsWithheld)
	}

	if !spec.RefProtected && spec.Location.Connection == "" {
		return fmt.Errorf("%w: the code location has no connection to check branch protection: "+
			"set a connection on the unit and start the job again", ErrSecretsWithheld)
	}

	if !spec.RefProtected {
		return fmt.Errorf("%w: ref %q is not a protected branch, and a profile covers the unit: "+
			"start the job from a protected branch", ErrSecretsWithheld, spec.Location.Ref)
	}

	return nil
}
