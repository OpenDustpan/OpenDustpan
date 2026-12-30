package job

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
)

type makerEvidence struct {
	PrincipalIDs

	token accesstoken.Token
	err   error
}

func (m makerEvidence) ApprovalToken(_ context.Context, id string) (accesstoken.Token, error) {
	if id != "tok-1" {
		panic("unexpected token ID")
	}

	return m.token, m.err
}

func TestTokenCreatedByStarter(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, starterID, makerID, subject, want string
	}{
		{"same principal", "prn-1", "prn-1", "alice", "true"},
		{"reused subject", "prn-1", "prn-2", "alice", "false"},
		{"bootstrap", "", "", "alice", "true"},
		{"other operator", "", "", "bob", "false"},
		{"no maker", "", "", "", "unknown"},
		{"missing maker ID", "prn-1", "", "alice", "unknown"},
		{"missing starter ID", "", "prn-1", "alice", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				s service
				j Job
			)
			j.StartedBy, j.StartedByID = "alice", tc.starterID
			var token accesstoken.Token
			token.ID, token.PrincipalID, token.MakerID, token.CreatedBy = "tok-1", "prn-bot", tc.makerID, tc.subject
			s.principals = makerEvidence{PrincipalIDs: nil, token: token, err: nil}
			if got := s.tokenCreatedByStarter(t.Context(), &j, "tok-1", "prn-bot"); got != tc.want {
				t.Fatalf("tokenCreatedByStarter = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestUnknownTokenMaker(t *testing.T) {
	t.Parallel()

	var (
		s     service
		j     Job
		token accesstoken.Token
	)

	j.StartedByID = "prn-1"
	token.MakerID = j.StartedByID
	token.ID, token.PrincipalID = "tok-1", "prn-bot"
	for _, tc := range []struct {
		name, id, owner string
		err             error
	}{
		{"read failed", "tok-1", "prn-bot", accesstoken.ErrNotFound},
		{"wrong token", "tok-2", "prn-bot", nil},
		{"wrong principal", "tok-1", "prn-other", nil},
	} {
		token.ID, token.PrincipalID = tc.id, tc.owner
		s.principals = makerEvidence{PrincipalIDs: nil, token: token, err: tc.err}
		if got := s.tokenCreatedByStarter(t.Context(), &j, "tok-1", "prn-bot"); got != "unknown" {
			t.Errorf("%s: got %s, want unknown", tc.name, got)
		}
	}
}
