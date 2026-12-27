package access

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// CollectionUnitCapForTest exposes the resolution of the cap of the export
// of a collection to the black-box tests of the package.
func CollectionUnitCapForTest(ctx context.Context, settings Settings) int {
	return collectionUnitCap(ctx, settings)
}

// BoundCollectionUnitCapForTest exposes the bound of the cap of the export of
// a collection to the black-box tests of the package.
func BoundCollectionUnitCapForTest(n int) int {
	return boundCollectionUnitCap(n)
}

// ErrNoReachReadInWriteForTest exposes the refusal of a reach read in a write
// transaction to the black-box tests of the package.
var ErrNoReachReadInWriteForTest = errNoReachReadInWrite

// CoverProofResultForTest is what NewCoverProofForTest returns: the sorted
// action and object pairs of the proof, whether a proof exists, and the
// actions that the holder lacks.
type CoverProofResultForTest struct {
	Approved []HeldAction
	HasProof bool
	Missing  []HeldAction
}

// NewCoverProofForTest exposes newCoverProof to the black-box tests of the
// package.
func NewCoverProofForTest(ctx context.Context, holder, target Reach) (CoverProofResultForTest, error) {
	proof, missing, err := newCoverProof(ctx, holder, targetOf(target))
	if err != nil {
		return CoverProofResultForTest{Approved: nil, HasProof: proof != nil, Missing: missing}, err
	}

	res := CoverProofResultForTest{Approved: nil, HasProof: proof != nil, Missing: missing}
	if proof != nil {
		res.Approved = proof.ApprovedReach()
	}

	return res, nil
}

// targetOf returns r as a target with no disabled principal.
func targetOf(r Reach) Reach {
	r.target = &targetWalk{root: "", disabled: nil}

	return r
}

// RequireNoCoverProofForTest exposes the refusal of a missing proof to the
// black-box tests of the package. It passes the zero value of the proof,
// which is no proof.
func RequireNoCoverProofForTest() error {
	return requireCoverProof(nil)
}

// RequireCoverProofFromCompareForTest passes a proof that holds the actions
// of target to the refusal of a missing proof.
func RequireCoverProofFromCompareForTest(target Reach) error {
	return requireCoverProof(&coverProof{reach: target.heldActions()})
}

// ErrNoCoverProofForTest exposes the cause of the refusal of a missing proof.
var ErrNoCoverProofForTest = errNoCoverProof

// RefuseReachNoProofForTest exposes the last step of the reach check of a
// grant. It passes a compare that failed no read, holds no missing action
// and gave no proof.
func RefuseReachNoProofForTest(ctx context.Context, principalID string) error {
	var holder Reach

	return refuseReach(
		ctx,
		principalID,
		reachCheck{holder: holder, target: emptyTarget(), proof: nil, missing: nil},
		nil,
	)
}

// RefuseReachWithProofForTest passes a compare that approved the reach of
// target: no failed read, no missing action and a proof.
func RefuseReachWithProofForTest(ctx context.Context, principalID string, target Reach) error {
	var holder Reach

	check := reachCheck{
		holder:  holder,
		target:  emptyTarget(),
		proof:   &coverProof{reach: target.heldActions()},
		missing: nil,
	}

	return refuseReach(ctx, principalID, check, nil)
}

// GrantWithProofForTest runs Grant and exposes a reader for the proof
// from the write transaction.
func (s *Service) GrantWithProofForTest(
	ctx context.Context, e audit.Entry, granter identity.Principal, in GrantInput,
) (func() []HeldAction, error) {
	ref, err := s.GrantWithReferenceForTest(ctx, e, granter, in)
	if ref == nil || ref.proof == nil {
		return nil, err
	}

	return ref.proof.ApprovedReach, err
}

// GrantWithReferenceForTest exposes the reference of the actual grant write.
func (s *Service) GrantWithReferenceForTest(
	ctx context.Context, e audit.Entry, granter identity.Principal, in GrantInput,
) (*grantReference, error) {
	_, ref, err := grantWithReference(ctx, s, e, granter, decidedInput{GrantInput: in, decision: nil})

	return ref, err
}

// RoleReachForTest reports whether the role supplies the reference.
func (r *grantReference) RoleReachForTest() ([]HeldAction, bool) {
	return r.roleReach, r.proof == nil && r.principalReach == nil
}

// TrustDecisionCheckForTest returns the check of the decision on the trust of
// the group of g, without the other checks of a grant.
func (s *Service) TrustDecisionCheckForTest(
	ctx context.Context, granter identity.Principal, g Grant, decision *bool,
) GrantCheck {
	return s.trustDecisionCheck(ctx, granter, g, decision)
}

// PrincipalReachForTest returns only the administrator reference.
func (r *grantReference) PrincipalReachForTest() []HeldAction {
	if r.proof != nil || r.roleReach != nil {
		return nil
	}

	return r.principalReach
}

// ProofReachForTest returns the reach of the cover proof, and false when no
// proof supplies the reference.
func (r *grantReference) ProofReachForTest() ([]HeldAction, bool) {
	if r.proof == nil {
		return nil, false
	}

	return r.proof.ApprovedReach(), true
}

// ReachForTest returns the actions of the ordinary reach walk.
func (s *Service) ReachForTest(ctx context.Context, id string) ([]HeldAction, error) {
	reach, err := ReachOf(ctx, s.reach, id)
	if err != nil {
		return nil, err
	}
	return reach.heldActions(), nil
}
