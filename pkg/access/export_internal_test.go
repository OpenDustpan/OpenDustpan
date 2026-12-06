package access

import "context"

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
		return CoverProofResultForTest{HasProof: proof != nil, Missing: missing}, err
	}

	res := CoverProofResultForTest{HasProof: proof != nil, Missing: missing}
	if proof != nil {
		res.Approved = proof.ApprovedReach()
	}

	return res, nil
}

// RequireCoverProofForTest exposes the refusal of a missing proof to the
// black-box tests of the package. With hasProof false it passes the zero
// value of the proof, which is no proof.
func RequireCoverProofForTest(hasProof bool, target Reach) error {
	var proof *coverProof
	if hasProof {
		proof = &coverProof{reach: target.heldActions()}
	}

	return requireCoverProof(proof)
}
