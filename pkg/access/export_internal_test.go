package access

import (
	"context"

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
	proof, missing, err := newCoverProof(ctx, holder, target)
	if err != nil {
		return CoverProofResultForTest{Approved: nil, HasProof: proof != nil, Missing: missing}, err
	}

	res := CoverProofResultForTest{Approved: nil, HasProof: proof != nil, Missing: missing}
	if proof != nil {
		res.Approved = proof.ApprovedReach()
	}

	return res, nil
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

	return refuseReach(ctx, principalID, reachCheck{holder: holder, proof: nil, missing: nil}, nil)
}

// RefuseReachWithProofForTest passes a compare that approved the reach of
// target: no failed read, no missing action and a proof.
func RefuseReachWithProofForTest(ctx context.Context, principalID string, target Reach) error {
	var holder Reach

	check := reachCheck{holder: holder, proof: &coverProof{reach: target.heldActions()}, missing: nil}

	return refuseReach(ctx, principalID, check, nil)
}

// GrantProofForTest repeats the grant comparison and returns the reader
// of that one proof so a test can check two reads of it.
func (s *Service) GrantProofForTest(
	ctx context.Context, granter identity.Principal, principalID string,
) (func() []HeldAction, error) {
	check, err := s.missingReachActions(ctx, granter, principalID)
	if refusal := refuseReach(ctx, principalID, check, err); refusal != nil {
		return nil, refusal
	}

	return check.proof.ApprovedReach, nil
}
