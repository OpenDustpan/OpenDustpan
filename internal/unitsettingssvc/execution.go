package unitsettingssvc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// Revisions reads the revisions of the profiles. profile.Store implements it. It has no
// method that opens a profile, so the execution settings never give a value or a
// credential of a profile to a job.
type Revisions interface {
	// Revision reads the revision that at names of the live profile id of ns, or
	// profile.ErrNotFound. The zero At names the newest revision.
	Revision(ctx context.Context, ns namespace.Name, id profile.ID, at profile.At) (profile.Revision, error)
}

// matchesRevision checks the identity of the returned revision. Zero requests
// the newest revision, but the result must have a positive number.
//
// Defense in depth: each read checks the result independently of the store
// and of earlier checks at settings write or job start. Otherwise a job could
// record one profile as the source of commands from another.
func matchesRevision(r *profile.Revision, id string, number int) bool {
	return r.Profile == profile.ID(id) && r.Number > 0 && (number == 0 || r.Number == number)
}

// SettingsReader reads the record of a unit. unitsettings.Store implements it.
type SettingsReader interface {
	// Get returns the record of unit, or unitsettings.ErrNotFound for a unit with none.
	Get(ctx context.Context, unit identity.Object) (unitsettings.Settings, error)
}

// Execution gives the execution settings of the jobs of a unit. It implements
// the job execution resolver and the job revision check.
type Execution struct {
	settings  SettingsReader
	revisions Revisions
}

// NewExecution returns the resolver over the settings of the units and the revisions of
// the profiles. Nil revisions means that the server keeps no profiles, so a unit that
// selects one starts no job.
func NewExecution(settings SettingsReader, revisions Revisions) (*Execution, error) {
	if settings == nil {
		return nil, fmt.Errorf("%w: unit settings store", ErrMissingDependency)
	}

	return &Execution{settings: settings, revisions: revisions}, nil
}

// Source is what the execution settings of a unit name now. Revision, Digest and Block are
// set for the source profile only, and only when the server read them.
type Source struct {
	Source   job.ExecutionSource
	Profile  string
	Revision int
	Digest   string
	Block    execution.Block
}

// Read returns the source of the execution settings that a start of unit would use now. It
// returns a *job.ExecutionRefusedError, with what it read, for a source that a start
// refuses.
func (x *Execution) Read(ctx context.Context, unit identity.Object) (Source, error) {
	none := Source{Source: job.SourceDefault, Profile: "", Revision: 0, Digest: "", Block: execution.Block{}}

	s, err := x.settings.Get(ctx, unit)

	switch {
	case errors.Is(err, unitsettings.ErrNotFound):
		return none, nil
	case err != nil:
		return none, fmt.Errorf("settings of %s: %w", unit, err)
	}

	switch s.Execution.Source {
	case "", job.SourceDefault:
		return none, nil
	case job.SourceProfile:
	default:
		// Defense in depth: the settings refuse an unknown source at each write and each
		// read. This case stays so that a source that this version does not know never
		// gives the default of the tool, and it does not rely on the settings.
		return none, refuse(
			none.Source,
			none.Revision,
			job.ExecutionSourceMissing,
			"the execution source of the unit is not known",
		)
	}

	out := none
	out.Source, out.Profile = job.SourceProfile, s.Execution.Profile

	if len(s.Steps) > 0 {
		return out, refuse(out.Source, out.Revision, job.ExecutionStoredSteps,
			"the unit "+unit.UnitName()+" stores custom steps and selects a profile for its commands: "+
				"put the steps in the profile and remove them from the settings of the unit")
	}

	return x.readProfile(ctx, unit.Namespace(), out)
}

// Resolve implements the job execution resolver.
func (x *Execution) Resolve(ctx context.Context, spec *job.Spec) ([]job.Step, job.Execution, error) {
	var none job.Execution

	src, err := x.Read(ctx, spec.Unit)
	if err != nil {
		return nil, none, err
	}

	if src.Source == job.SourceDefault {
		return nil, none, nil
	}

	origin := job.ProfileOrigin(src.Profile, src.Revision, src.Digest)
	stepsOrigin, timeoutsOrigin := job.DefaultOrigin(), job.DefaultOrigin()

	steps, ok := src.Block.Commands(spec.Operation)
	if ok {
		stepsOrigin = origin
	}

	timeouts, err := timeoutsOf(&src.Block, spec.Operation)
	if err != nil {
		return nil, none, err
	}

	if len(timeouts) > 0 {
		timeoutsOrigin = origin
	}

	e, err := job.NewExecution(stepsOrigin, timeouts, timeoutsOrigin)
	if err != nil {
		return nil, none, fmt.Errorf("evidence of the execution settings: %w", err)
	}

	return steps, e, nil
}

// timeoutsOf returns the time limits of b for the phases of op.
func timeoutsOf(b *execution.Block, op job.Operation) (map[job.PhaseKind]time.Duration, error) {
	phases, err := job.DefaultPhases(job.ExecutorRunner, op)
	if err != nil {
		return nil, fmt.Errorf("phases of the time limits: %w", err)
	}

	out := map[job.PhaseKind]time.Duration{}

	for _, phase := range phases {
		if d, ok := b.Timeout(phase); ok {
			out[phase] = d
		}
	}

	return out, nil
}

// Usable implements the job revision check.
func (x *Execution) Usable(ctx context.Context, ns namespace.Name, profileID string, revision int) error {
	gone := &job.ExecutionRefusedError{
		Reason: job.ExecutionPlanRevision, Source: job.SourceProfile, Version: strconv.Itoa(revision),
		Detail: job.ReasonPlanRevision,
	}

	// The number 0 names the newest revision in the store, so it never names the revision
	// of a job.
	if x.revisions == nil || revision < 1 {
		return gone
	}

	r, err := x.revisions.Revision(ctx, ns, profile.ID(profileID), profile.At{Number: revision, Tag: ""})

	switch {
	case errors.Is(err, profile.ErrNotFound):
		return gone
	case err != nil:
		return fmt.Errorf("revision of a profile: %w", err)
	case r.Retracted != nil || !matchesRevision(&r, profileID, revision):
		return gone
	}

	return nil
}

// readProfile completes out with the newest revision of its profile.
func (x *Execution) readProfile(ctx context.Context, ns namespace.Name, out Source) (Source, error) {
	missing := func(text string) error {
		return refuse(out.Source, out.Revision, job.ExecutionSourceMissing,
			"the profile "+out.Profile+" of the execution settings "+text)
	}

	if x.revisions == nil {
		return out, missing("cannot be read: the server keeps no profiles")
	}

	r, err := x.revisions.Revision(ctx, ns, profile.ID(out.Profile), profile.At{Number: 0, Tag: ""})

	switch {
	case errors.Is(err, profile.ErrNotFound):
		return out, missing("does not exist: select another source in the settings of the unit")
	case err != nil:
		return out, fmt.Errorf("profile of the execution settings: %w", err)
	case !matchesRevision(&r, out.Profile, 0):
		return out, missing("has no matching revision: check the profile in the settings of the unit")
	}

	out.Revision = r.Number

	// Defense in depth: a profile refuses the retraction of its newest revision. This
	// check stays so that damaged data never starts a retracted command, and it does not
	// rely on that rule.
	if r.Retracted != nil {
		return out, missing("has a retracted newest revision: save a new one")
	}

	doc, err := profile.ParseDocument(r.Document)

	switch {
	case errors.Is(err, execution.ErrLimit):
		return out, refuseLimit(out.Profile, out.Revision)
	case err != nil:
		// The text of the error can hold a part of the document, so the refusal has none.
		return out, refuse(out.Source, out.Revision, job.ExecutionInvalid,
			"revision "+strconv.Itoa(r.Number)+" of the profile "+out.Profile+
				" is not a valid document: save a new one")
	}

	text, ok, err := doc.ExecutionText()
	if err != nil || !ok {
		return out, missing("has no execution block: add one, or select another source in the settings of the unit")
	}

	return readBlock(out, text)
}

// readBlock completes out with the block in text and its digest.
func readBlock(out Source, text []byte) (Source, error) {
	// Defense in depth: ParseDocument checked the block as a part of the document. This
	// decode reads the text whose digest the job stores, so the evidence and the steps are
	// of the same text.
	block, err := execution.ParseBlock(text)

	switch {
	case errors.Is(err, execution.ErrLimit):
		return out, refuseLimit(out.Profile, out.Revision)
	case err != nil:
		return out, refuse(out.Source, out.Revision, job.ExecutionInvalid,
			"the execution block of the profile "+out.Profile+" is not valid")
	}

	sum := sha256.Sum256(text)
	out.Digest, out.Block = "sha256:"+hex.EncodeToString(sum[:]), block

	if block.Image() != "" {
		return out, refuse(out.Source, out.Revision, job.ExecutionImageUnsupported,
			"the execution block of the profile "+out.Profile+" names an image, and no runner of this version "+
				"starts a container: remove the image")
	}

	return out, nil
}

// refuse returns the refusal of source at revision, which is zero when the server read none.
func refuse(source job.ExecutionSource, revision int, reason, detail string) error {
	version := ""
	if revision > 0 {
		version = strconv.Itoa(revision)
	}

	return &job.ExecutionRefusedError{Reason: reason, Source: source, Version: version, Detail: detail}
}

// refuseLimit is the refusal of a block above the limit.
func refuseLimit(id string, revision int) error {
	return refuse(job.SourceProfile, revision, job.ExecutionLimit,
		"the execution block of the profile "+id+" is too large")
}
