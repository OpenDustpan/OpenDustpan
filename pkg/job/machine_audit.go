package job

import (
	"context"
	"strconv"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
)

// unknownMaker records that the comparison could not be made.
const unknownMaker = "unknown"

// A tokenMakerReader is an capability of the principal reader.
// Its answer is evidence about the issuing caller, never an authorization.
type tokenMakerReader interface {
	ApprovalToken(ctx context.Context, id string) (accesstoken.Token, error)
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

// tokenCreatedByStarter compares stable IDs before labels so that a new
// principal with a reused name cannot inherit the old one's identity.
// A bootstrap administrator can have a subject but no principal record.
func (s *service) tokenCreatedByStarter(ctx context.Context, j *Job, tokenID, principalID string) string {
	reader, ok := s.principals.(tokenMakerReader)
	if !ok || tokenID == "" || principalID == "" {
		return unknownMaker
	}

	token, err := reader.ApprovalToken(ctx, tokenID)
	if err != nil || token.ID != tokenID || token.PrincipalID != principalID {
		return unknownMaker
	}

	return compareMaker(j, token.MakerID, token.CreatedBy)
}

func compareMaker(j *Job, id, subject string) string {
	switch {
	case id != "" && j.StartedByID != "":
		return strconv.FormatBool(id == j.StartedByID)
	case id == "" && j.StartedByID == "" && subject != "" && j.StartedBy != "":
		return strconv.FormatBool(subject == j.StartedBy)
	default:
		return unknownMaker
	}
}
