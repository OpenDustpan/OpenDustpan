package job

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
)

// checkedPlanPart records a match for one part. It proves nothing about
// the mode of a plan or the relation between its display and apply parts.
type checkedPlanPart struct {
	plain PlanCommitPart
}

// checkUploadedPlan checks one part against its plaintext. Defense in depth:
// check the declaration even if CommitPlan already called CheckPlanParts.
// The result describes bytes only. It gives no authority to store a plan.
func checkUploadedPlan(want PlanCommitPart, plain io.Reader) (checkedPlanPart, error) {
	switch {
	case want.Kind != OutputPlanDisplay && want.Kind != OutputPlanApply:
		return checkedPlanPart{}, fmt.Errorf("%w: unknown plan part", ErrInvalid)
	case !ValidHash(want.SHA256):
		return checkedPlanPart{}, fmt.Errorf("%w: invalid plan part hash", ErrInvalid)
	case want.Size < 0 || want.Size > MaxPlanPart:
		return checkedPlanPart{}, fmt.Errorf("%w: invalid plan part size", ErrInvalid)
	case plain == nil:
		return checkedPlanPart{}, fmt.Errorf("%w: missing plan part", ErrInvalid)
	}

	got, err := readPlanPlaintext(want.Kind, plain)
	if err != nil {
		return checkedPlanPart{}, err
	}

	if got.Size != want.Size || got.SHA256 != want.SHA256 {
		return checkedPlanPart{}, fmt.Errorf(
			"%w: plan part %q is not the part that the commit names",
			ErrHashMismatch,
			want.Kind,
		)
	}

	return checkedPlanPart{plain: got}, nil
}

// readPlanPlaintext reads one extra byte to detect a part above the limit
// even when the caller supplied the hash of the prefix at the limit.
func readPlanPlaintext(kind OutputKind, plain io.Reader) (PlanCommitPart, error) {
	sum := sha256.New()

	size, err := io.Copy(sum, io.LimitReader(plain, MaxPlanPart+1))
	if err != nil {
		return PlanCommitPart{}, fmt.Errorf("read plan part %q: %w", kind, err)
	}

	if size > MaxPlanPart {
		return PlanCommitPart{}, fmt.Errorf("%w: plan part %q is above %d bytes", ErrInvalid, kind, MaxPlanPart)
	}

	return PlanCommitPart{Kind: kind, Size: size, SHA256: hex.EncodeToString(sum.Sum(nil))}, nil
}
