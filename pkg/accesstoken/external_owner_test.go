package accesstoken_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
)

var errOwnerUnread = errors.New("the owner cannot be read")

// ownerStore answers the read of the owner with external and err. The store
// under it has no external service principal, so it takes each token.
type ownerStore struct {
	*sqlite.Store

	err      error
	external bool
}

func (s ownerStore) OwnerIsExternal(context.Context, string) (bool, error) { return s.external, s.err }

// TestServiceTokenOfExternalOwner proves the layer of the token service alone:
// the store under it would take the token.
func TestServiceTokenOfExternalOwner(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		read, want error
		external   bool
	}{
		"an external service principal":    {external: true, read: nil, want: accesstoken.ErrExternalOwner},
		"an owner that cannot be read":     {external: false, read: errOwnerUnread, want: errOwnerUnread},
		"a service principal with a token": {external: false, read: nil, want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)
			old, _ := f.create(t, f.service, "old")

			svc, err := accesstoken.NewService(accesstoken.Config{
				Store: ownerStore{Store: f.store, external: tc.external, err: tc.read}, Principals: f.store,
				Audit: f.store, Guard: noStepGuard(t), Authorizer: nil,
				Reach: access.ReachConfig{
					Settings: nil, Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil,
					Now: nil,
				},
				Now: f.clock.Now, NewID: nil, Makers: nil, TempAdmins: nil, Logger: nil,
			})
			if err != nil {
				t.Fatalf("token service: %v", err)
			}

			before := tokensOf(t, &f)
			checkMakes(t, svc, f.service.ID, old.ID, tc.want)

			want := before
			if tc.want == nil {
				want += 2
			}

			if n := tokensOf(t, &f); n != want {
				t.Errorf("tokens = %d, want %d", n, want)
			}
		})
	}
}

// tokensOf returns the number of the tokens of the service principal of f.
func tokensOf(t *testing.T, f *fixture) int64 {
	t.Helper()

	page, err := f.svc.List(t.Context(), accesstoken.PageRequest{
		PrincipalID: f.service.ID, Cursor: "", Filter: accesstoken.FilterAll, Limit: 0,
	})
	if err != nil {
		t.Fatalf("list the tokens: %v", err)
	}

	return page.Total
}

// checkMakes makes a token of the principal owner and rotates the token oldID,
// and wants the error want and no secret for both.
func checkMakes(t *testing.T, svc *accesstoken.Service, owner, oldID string, want error) {
	t.Helper()

	_, made, createErr := svc.Create(t.Context(), admin(), caller(), accesstoken.ScopeService,
		accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: owner, Name: "new"})
	_, rotated, rotateErr := svc.Rotate(t.Context(), admin(), caller(), accesstoken.RotateInput{
		OldEndsAt: nil, ExpiresAt: time.Time{}, ID: oldID, Scope: accesstoken.ScopeService,
	})

	if !errors.Is(createErr, want) || !errors.Is(rotateErr, want) {
		t.Errorf("Create = %v and Rotate = %v, want %v", createErr, rotateErr, want)
	}

	if want != nil && (made.Reveal() != "" || rotated.Reveal() != "") {
		t.Error("a refused token has a secret")
	}
}
