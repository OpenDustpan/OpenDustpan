package dustpan

import (
	"context"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/principal"
)

type makerEvidence struct {
	principal.Store

	token accesstoken.Token
	err   error
}

func (m makerEvidence) GetToken(_ context.Context, id string) (accesstoken.Token, error) {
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

			var token accesstoken.Token
			token.ID, token.PrincipalID, token.MakerID, token.CreatedBy = "tok-1", "prn-bot", tc.makerID, tc.subject
			reader := jobGroups{principals: makerEvidence{Store: nil, token: token, err: nil}}
			made, err := reader.ApprovalTokenMadeBy(t.Context(), "tok-1", "prn-bot", tc.starterID, "alice")
			got := strconv.FormatBool(made)
			if err != nil {
				got = "unknown"
			}

			if got != tc.want {
				t.Fatalf("tokenCreatedByStarter = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestUnknownTokenMaker(t *testing.T) {
	t.Parallel()

	var token accesstoken.Token
	token.MakerID = "prn-1"

	for _, tc := range []struct {
		name, id, owner string
		err             error
	}{
		{"read failed", "tok-1", "prn-bot", accesstoken.ErrNotFound},
		{"wrong token", "tok-2", "prn-bot", nil},
		{"wrong principal", "tok-1", "prn-other", nil},
	} {
		token.ID, token.PrincipalID = tc.id, tc.owner
		reader := jobGroups{principals: makerEvidence{Store: nil, token: token, err: tc.err}}
		if _, err := reader.ApprovalTokenMadeBy(t.Context(), "tok-1", "prn-bot", "prn-1", "alice"); err == nil {
			t.Errorf("%s: expected missing evidence", tc.name)
		}
	}
}
