package gate

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/collection"
)

// sameBasis reports whether stored is the basis want. It returns false when
// either of the two is empty, so a missing value never counts as a match.
func sameBasis(want, stored string) bool {
	if want == "" || stored == "" {
		return false
	}

	return subtle.ConstantTimeCompare([]byte(want), []byte(stored)) == 1
}

// RevisionOf returns the revision of cfg for a unit in the collection coll: a
// digest in lowercase hex. A store computes it in the transaction of a write,
// so that a configuration that commits after the check and before the write is
// seen.
//
// The order of the objects does not count. The revision covers each object in
// full and not only its version: an object that a person deletes and makes
// again starts at version 1. It returns ErrInvalid when cfg has no JSON form.
func RevisionOf(coll collection.Name, cfg Config) (string, error) {
	var entries []string

	add := func(kind string, objects ...any) error {
		for _, obj := range objects {
			raw, err := json.Marshal(obj)
			if err != nil {
				return fmt.Errorf("%w: revision of the gate configuration: %w", ErrInvalid, err)
			}

			entries = append(entries, kind+" "+string(raw))
		}

		return nil
	}

	for _, list := range []struct {
		kind    string
		objects []any
	}{
		{kind: "gate", objects: anyOf(cfg.Gates)},
		{kind: "access-limit", objects: anyOf(cfg.AccessLimits)},
		{kind: "approval-rule", objects: anyOf(cfg.ApprovalRules)},
		{kind: "ownership-rule", objects: anyOf(cfg.OwnershipRules)},
		{kind: "path-set", objects: anyOf(cfg.PathSets)},
		{kind: "approval-default", objects: anyOf(cfg.ApprovalDefaults)},
		{kind: "carry-over", objects: anyOf(cfg.CarryOver)},
	} {
		if err := add(list.kind, list.objects...); err != nil {
			return "", err
		}
	}

	slices.Sort(entries)

	return digestOf(struct {
		Collection string   `json:"collection"`
		Entries    []string `json:"entries"`
	}{Collection: coll.String(), Entries: entries})
}

// anyOf returns the elements of list as values of the type any.
func anyOf[T any](list []T) []any {
	out := make([]any, 0, len(list))
	for i := range list {
		out = append(out, list[i])
	}

	return out
}

// writeInputs holds what the gates of state.write read for one change.
type writeInputs struct {
	units []unitEval
	cfg   Config
	// basis is the basis of the decision: see basisOf.
	basis string
	// revision is the revision of cfg for the unit of the change.
	revision string
}

// readWriteInputs reads the facts and the configuration for c, and computes
// the basis from these same values. The evaluation uses the values that this
// function returns, so the basis never describes a later configuration.
func (s *Service) readWriteInputs(ctx context.Context, c Change) (writeInputs, error) {
	units, scopes, err := s.stateWriteUnits(ctx, c)
	if err != nil {
		return writeInputs{}, err
	}

	cfg, err := s.snapshot(ctx, scopes)
	if err != nil {
		return writeInputs{}, fmt.Errorf("%w: gate configuration: %w", ErrUnavailable, err)
	}

	in := writeInputs{units: units, cfg: cfg, basis: "", revision: ""}

	// The revision is of one unit. A change of more units keeps no basis, so
	// each later check of it evaluates the gates.
	if len(units) != 1 {
		return in, nil
	}

	in.revision, err = RevisionOf(collection.Name(units[0].facts.Unit.Collection), cfg)
	if err != nil {
		return writeInputs{}, err
	}

	in.basis, err = basisOf(c, &units[0], in.revision, s.engine.Version())

	return in, err
}

// basisOf returns the basis of the decision of c for u: a digest in lowercase
// hex of everything that the gates of state.write read. That is the
// configuration that holds for the unit, the principal, its groups, the fact
// document and the version of the engine. Two decisions with the same basis
// have the same answer.
//
// The basis does not cover the access limits as a decision: a limit can read
// the age of the authentication, which changes with time. The caller checks
// the limits each time.
func basisOf(c Change, u *unitEval, revision, engine string) (string, error) {
	groups := slices.Clone(c.Subject.GroupIDs)
	slices.Sort(groups)

	raw, err := json.Marshal(struct {
		Unit          string         `json:"unit"`
		UnitID        string         `json:"unitID"`
		Principal     string         `json:"principal"`
		Groups        []string       `json:"groups"`
		Facts         map[string]any `json:"facts"`
		Configuration string         `json:"configuration"`
		Engine        string         `json:"engine"`
		BreakGlass    string         `json:"breakGlass"`
	}{
		Unit: u.unit.String(), UnitID: u.id, Principal: c.Subject.PolicyPrincipal(), Groups: groups,
		Facts: u.doc, Configuration: revision, Engine: engine, BreakGlass: c.BreakGlass,
	})
	if err != nil {
		return "", fmt.Errorf("%w: basis of the decision: %w", ErrInvalid, err)
	}

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:]), nil
}

// GuardStateStart checks the start of a write that GuardStateWrite allowed
// before. stored is the Basis of that decision, or empty when none
// was stored.
//
// The access limits of the action hold for each start. The gates run again
// only when the basis of this moment is not stored: a gate, the person, a
// group, the collection or a label changed. Then the start meets the gates as
// a new write does, with a decision record. When nothing changed, the answer
// is allow with an empty Record. A start with a job token always meets the
// gates.
//
// The errors are the errors of GuardStateWrite.
func (s *Service) GuardStateStart(ctx context.Context, w StateWrite, stored string) (Decision, error) {
	ctx = withFactMemo(ctx)

	subject, err := s.writeSubject(ctx, w)
	if err != nil {
		return Decision{}, fmt.Errorf("state.write: %w", err)
	}

	if subject.Credential != CredentialJobToken && stored != "" {
		d, same, sameErr := s.unchangedStart(ctx, w, subject, stored)
		if sameErr != nil {
			return Decision{}, WithSubjectID(sameErr, subject.PrincipalID)
		}

		if same {
			d.subjectID = subject.PrincipalID

			return d, nil
		}
	}

	d, err := s.guardSubjectWrite(ctx, w, subject)
	if err != nil {
		return Decision{}, WithSubjectID(withJobClaim(err, subject.Job), subject.PrincipalID)
	}

	d.subjectID = subject.PrincipalID

	return d, nil
}

// unchangedStart checks the access limits of w and compares the basis of this
// moment with stored. It returns true with the decision allow when they are the
// same, and false when the gates must run.
func (s *Service) unchangedStart(
	ctx context.Context, w StateWrite, subject Subject, stored string,
) (Decision, bool, error) {
	if err := s.checkWriteLimits(ctx, w, subject); err != nil {
		return Decision{}, false, err
	}

	in, err := s.readWriteInputs(ctx, stateWriteChange(w, subject))
	if err != nil {
		return Decision{}, false, err
	}

	if !sameBasis(in.basis, stored) {
		var none Decision

		return none, false, nil
	}

	return Decision{
		Record: "", Result: ResultAllow, Requirements: nil, Warnings: nil, AutoApply: false,
		Basis: in.basis, Revision: in.revision, subjectID: "",
	}, true, nil
}
