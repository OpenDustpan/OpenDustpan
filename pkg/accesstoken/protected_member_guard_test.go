package accesstoken_test

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errSettingsRead is the read error of a settings port that fails.
var errSettingsRead = errors.New("settings unavailable")

// lateSettings is a settings port that answers the first allow reads from
// inner and fails each read after them. It counts the reads.
type lateSettings struct {
	inner access.Settings
	allow int64
	reads *atomic.Int64
}

func (s lateSettings) Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error) {
	if s.reads.Add(1) > s.allow {
		return setting.Item{}, errSettingsRead
	}

	return s.inner.Effective(ctx, scope, key)
}

// nilReadsStore is a token store that runs the issue check of a create with
// no transaction reads, as a broken adapter could.
type nilReadsStore struct {
	*sqlite.Store
}

func (s nilReadsStore) CreateToken(
	ctx context.Context, _ accesstoken.Token, _ accesstoken.Digest, _ audit.Entry, check accesstoken.IssueCheck,
) error {
	return check(ctx, nil)
}

// swappedPrincipals is a principal reader that answers the record of
// another principal for the ID id.
type swappedPrincipals struct {
	*sqlite.Store

	id    string
	other principal.Principal
}

func (p swappedPrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == p.id {
		return p.other, nil
	}

	return p.Store.GetPrincipal(ctx, id)
}

// tokenServiceOf returns a token service over the store of f with the
// reach config reach and newID as the ID source.
func tokenServiceOf(
	t *testing.T, f *reachFixture, store accesstoken.Store, reach access.ReachConfig, newID func(string) string,
) *accesstoken.Service {
	t.Helper()

	svc, err := accesstoken.NewService(accesstoken.Config{
		Store:      store,
		Principals: f.store,
		Audit:      f.store,
		Guard:      noStepGuard(t),
		Authorizer: f.authorizerOf(t),
		Reach:      reach,
		Now:        f.clock.Now,
		NewID:      newID,
		Makers:     nil,
		TempAdmins: nil,
		Logger:     nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	return svc
}

// TestProtectedMemberCheckReach proves that the reach check of a trust
// rule refuses a holder of principal:manage-tokens on the principal alone
// when the principal is in a protected group: a rule gives the tokens of
// its principal, as a token route does.
func TestProtectedMemberCheckReach(t *testing.T) {
	t.Parallel()

	f := newReachFixture(t)
	ctx := t.Context()

	if err := f.tokens.CheckReach(ctx, as(f.holder), f.ops.ID); err != nil {
		t.Fatalf("check reach before the group = %v, want no error", err)
	}

	group := operatorGroup(t, &f, access.RoleInstallationOperator, f.ops.ID)

	err := f.tokens.CheckReach(ctx, as(f.holder), f.ops.ID)
	if err == nil {
		t.Fatal("check reach of a holder on a protected member = nil, want a refusal")
	}

	checkChange(t, err, f.ops.ID, exceeds("server:backup on the installation"))

	if !strings.Contains(err.Error(), group.ID) {
		t.Fatalf("refusal %q does not name the group %q", err, group.ID)
	}

	refused, ok := errors.AsType[access.ReachRefusal](err)
	if !ok || len(refused.MissingActions()) == 0 {
		t.Fatalf("refusal %v names no missing action", err)
	}

	if adminErr := f.tokens.CheckReach(ctx, admin(), f.ops.ID); adminErr != nil {
		t.Fatalf("check reach of the administrator = %v, want no error", adminErr)
	}
}

// refusalMisses reports whether err is a reach refusal that names action as
// missing.
func refusalMisses(err error, action string) bool {
	refused, ok := errors.AsType[access.ReachRefusal](err)

	return ok && slices.ContainsFunc(refused.MissingActions(), func(h access.HeldAction) bool {
		return string(h.Action) == action
	})
}

// TestDataRoleMemberCheckReach proves that a group that writes in each
// namespace guards the tokens of its members as an operator group does, and
// that a group that only reads does not.
func TestDataRoleMemberCheckReach(t *testing.T) {
	t.Parallel()

	tests := []struct {
		role    string
		missing string
	}{
		{role: access.RoleViewer, missing: ""},
		{role: access.RoleWriter, missing: "unit:write"},
	}

	for _, tc := range tests {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()

			f := newReachFixture(t)
			group := operatorGroup(t, &f, tc.role, f.ops.ID)

			err := f.tokens.CheckReach(t.Context(), as(f.holder), f.ops.ID)

			if tc.missing == "" {
				if err != nil {
					t.Fatalf("check reach = %v, want no error", err)
				}

				return
			}

			if !errors.Is(err, accesstoken.ErrReachExceeded) || !strings.Contains(err.Error(), group.ID) {
				t.Fatalf("check reach = %v, want a refusal that names the group %q", err, group.ID)
			}

			if !refusalMisses(err, tc.missing) {
				t.Fatalf("refusal %v does not name the missing action %s", err, tc.missing)
			}
		})
	}
}

// TestProtectedMemberRotateLateGroup adds the membership after the checks
// before the write and before the rotation writes: only the check in the
// write transaction sees it. The old token must not change.
func TestProtectedMemberRotateLateGroup(t *testing.T) {
	t.Parallel()

	f := newReachFixture(t)
	ctx := t.Context()

	old, err := f.createAs(ctx, as(f.account), f.bare)
	if err != nil {
		t.Fatalf("create = %v", err)
	}

	var added atomic.Bool

	late := tokenServiceOf(t, &f, f.store, f.reach, func(prefix string) string {
		if added.CompareAndSwap(false, true) {
			if _, addErr := f.principals.AddMember(ctx, caller(), admin(), f.group.ID, f.bare.ID); addErr != nil {
				t.Errorf("add member: %v", addErr)
			}
		}

		return prefix + "late"
	})

	_, _, err = late.Rotate(ctx, as(f.account), caller(), accesstoken.RotateInput{
		ID: old.ID, Scope: accesstoken.ScopeService, ExpiresAt: time.Time{}, OldEndsAt: nil,
	})
	checkChange(t, err, f.bare.ID, exceeds("server:backup on the installation"))

	if !added.Load() {
		t.Fatal("the rotation did not reach the write")
	}

	got, err := f.store.GetToken(ctx, old.ID)
	if err != nil {
		t.Fatalf("get old token: %v", err)
	}

	if !reflect.DeepEqual(got, old) {
		t.Fatalf("old token = %+v, want it unchanged %+v", got, old)
	}

	if _, getErr := f.store.GetToken(ctx, "tok-late"); !errors.Is(getErr, accesstoken.ErrNotFound) {
		t.Fatalf("new token read = %v, want accesstoken.ErrNotFound", getErr)
	}
}

// TestIssueCheckFailsClosed sends hostile input to each guard of the check
// in the write transaction: a settings read that fails before the lock,
// and a store that hands the check no reads.
func TestIssueCheckFailsClosed(t *testing.T) {
	t.Parallel()

	t.Run("settings read fails", func(t *testing.T) {
		t.Parallel()

		f := newReachFixture(t)
		ctx := t.Context()

		// Count the settings reads of a create that passes. The last one
		// is the read of the check in the write transaction.
		counted := lateSettings{inner: f.reach.Settings, allow: math.MaxInt64, reads: new(atomic.Int64)}
		cfg := f.reach
		cfg.Settings = counted

		svc := tokenServiceOf(t, &f, f.store, cfg, nil)
		first := accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: f.ops.ID, Name: "first"}

		if _, _, err := svc.Create(ctx, as(f.holder), caller(), accesstoken.ScopeService, first); err != nil {
			t.Fatalf("create = %v", err)
		}

		cfg.Settings = lateSettings{inner: f.reach.Settings, allow: counted.reads.Load() - 1, reads: new(atomic.Int64)}
		svc = tokenServiceOf(t, &f, f.store, cfg, nil)

		tok, _, err := svc.Create(ctx, as(f.holder), caller(), accesstoken.ScopeService,
			accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: f.ops.ID, Name: "second"})
		if !errors.Is(err, errSettingsRead) || !errors.Is(err, identity.ErrDenied) || tok.ID != "" {
			t.Fatalf("create = %+v, %v, want the settings read error", tok, err)
		}
	})

	t.Run("no transaction reads", func(t *testing.T) {
		t.Parallel()

		f := newReachFixture(t)

		svc := tokenServiceOf(t, &f, nilReadsStore{Store: f.store}, f.reach, nil)

		_, _, err := svc.Create(t.Context(), as(f.holder), caller(), accesstoken.ScopeService,
			accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: f.ops.ID, Name: "ci"})
		if !errors.Is(err, access.ErrMissingDependency) || !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("create = %v, want access.ErrMissingDependency", err)
		}
	})

	t.Run("rule check with no transaction reads", func(t *testing.T) {
		t.Parallel()

		f := newReachFixture(t)

		err := f.tokens.RuleIssueCheck(t.Context(), as(f.holder), f.ops.ID)(t.Context(), nil)
		if !errors.Is(err, access.ErrMissingDependency) || !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("rule check = %v, want access.ErrMissingDependency", err)
		}
	})
}

// TestProtectedGroupsRecipientMismatch gives the protected group check a
// principal reader that answers another principal for the recipient. The
// other principal is in no group, so only the ID guard refuses it.
func TestProtectedGroupsRecipientMismatch(t *testing.T) {
	t.Parallel()

	f := newReachFixture(t)
	operatorGroup(t, &f, access.RoleInstallationOperator, f.ops.ID)

	svc := f.newServiceWith(t, f.reach, swappedPrincipals{Store: f.store, id: f.ops.ID, other: f.bare})

	err := svc.CheckReach(t.Context(), as(f.holder), f.ops.ID)
	if !errors.Is(err, access.ErrInvalid) || !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("check reach = %v, want access.ErrInvalid", err)
	}
}

// TestRuleIssueCheckLateGroup runs the check of a trust rule write with the
// reads of a real write transaction, after a membership that the checks
// before the write did not see.
func TestRuleIssueCheckLateGroup(t *testing.T) {
	t.Parallel()

	f := newReachFixture(t)
	ctx := t.Context()

	check := f.tokens.RuleIssueCheck(ctx, as(f.holder), f.ops.ID)
	if err := f.tokens.CheckReach(ctx, as(f.holder), f.ops.ID); err != nil {
		t.Fatalf("check reach = %v, want no error", err)
	}

	group := operatorGroup(t, &f, access.RoleInstallationOperator, f.ops.ID)

	// The token store runs the check in its write transaction, as the
	// trust rule store does.
	svc := tokenServiceOf(t, &f, checkStore{Store: f.store, check: check}, f.reach, nil)

	_, _, err := svc.Create(ctx, admin(), caller(), accesstoken.ScopeService,
		accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: f.ops.ID, Name: "ci"})
	checkChange(t, err, f.ops.ID, exceeds("server:backup on the installation"))

	if !strings.Contains(err.Error(), group.ID) {
		t.Fatalf("refusal %q does not name the group %q", err, group.ID)
	}
}

// checkStore is a token store that runs check in place of the check of the
// service, in the write transaction of the store.
type checkStore struct {
	*sqlite.Store

	check accesstoken.IssueCheck
}

func (s checkStore) CreateToken(
	ctx context.Context, t accesstoken.Token, d accesstoken.Digest, e audit.Entry, _ accesstoken.IssueCheck,
) error {
	return s.Store.CreateToken(ctx, t, d, e, s.check)
}
