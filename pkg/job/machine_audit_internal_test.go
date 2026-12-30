package job

import (
	"context"
	"errors"
	"testing"
)

type unavailableMaker struct{ PrincipalIDs }

func (unavailableMaker) ApprovalTokenMadeBy(context.Context, string, string, string, string) (bool, error) {
	return false, errors.ErrUnsupported
}

func TestTokenMakerUnavailable(t *testing.T) {
	t.Parallel()

	var (
		s service
		j Job
	)
	s.principals = unavailableMaker{PrincipalIDs: nil}
	if got := s.tokenCreatedByStarter(t.Context(), &j, "tok-1", "prn-bot"); got != "unknown" {
		t.Fatalf("tokenCreatedByStarter = %s, want unknown", got)
	}
}
