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

// knownMaker would confirm the starter even for an incomplete lookup.
type knownMaker struct{ PrincipalIDs }

func (knownMaker) ApprovalTokenMadeBy(context.Context, string, string, string, string) (bool, error) {
	return true, nil
}

func TestTokenMakerNeedsBothIDs(t *testing.T) {
	t.Parallel()

	maker := knownMaker{PrincipalIDs: nil}
	for _, tc := range []struct {
		name                   string
		reader                 PrincipalIDs
		token, principal, want string
	}{
		{"no reader", nil, "tok-1", "prn-bot", "unknown"},
		{"no token", maker, "", "prn-bot", "unknown"},
		{"no principal", maker, "tok-1", "", "unknown"},
		{"both IDs", maker, "tok-1", "prn-bot", "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				s service
				j Job
			)
			s.principals = tc.reader
			if got := s.tokenCreatedByStarter(t.Context(), &j, tc.token, tc.principal); got != tc.want {
				t.Fatalf("tokenCreatedByStarter = %s, want %s", got, tc.want)
			}
		})
	}
}
