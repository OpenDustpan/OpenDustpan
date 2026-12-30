package job

import (
	"context"
	"strconv"

	"opendustpan.org/opendustpan/pkg/audit"
)

// unknownMaker records that the comparison could not be made.
const unknownMaker = "unknown"

// A tokenMakerReader is an optional capability of the principal reader.
// Its answer is evidence about the issuing caller, never an authorization.
type tokenMakerReader interface {
	ApprovalTokenMadeBy(ctx context.Context, tokenID, principalID, starterID, starter string) (bool, error)
}

func (s *service) machineChanges(ctx context.Context, j *Job, tokenID string, ap *Approval) []audit.Change {
	changes := []audit.Change{
		{Key: "machine", Old: nil, New: "true", Layer: "", TakesEffect: ""},
		{Key: "credential", Old: nil, New: string(ap.Credential), Layer: "", TakesEffect: ""},
	}

	// A rejection needs no machine ID. checkRejector checks the right to cancel.
	if ap.MachineID != "" {
		changes = append(
			changes,
			audit.Change{Key: "machineId", Old: nil, New: ap.MachineID, Layer: "", TakesEffect: ""},
		)
	}

	if ap.Verdict == VerdictApprove {
		changes = append(changes, audit.Change{
			Key: "tokenCreatedByStarter", Old: nil, New: s.tokenCreatedByStarter(ctx, j, tokenID, ap.MachineID),
			Layer: "", TakesEffect: "",
		})
	}

	return changes
}

// tokenCreatedByStarter records missing evidence as unknown. A failed
// comparison must not make a token appear to have an independent issuer.
func (s *service) tokenCreatedByStarter(ctx context.Context, j *Job, tokenID, principalID string) string {
	reader, ok := s.principals.(tokenMakerReader)
	if !ok || tokenID == "" || principalID == "" {
		return unknownMaker
	}

	made, err := reader.ApprovalTokenMadeBy(ctx, tokenID, principalID, j.StartedByID, j.StartedBy)
	if err != nil {
		return unknownMaker
	}

	return strconv.FormatBool(made)
}
