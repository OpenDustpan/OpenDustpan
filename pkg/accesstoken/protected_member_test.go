package accesstoken_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

type memberIssueCase struct {
	name         string
	expire, late bool
	want         refusal
}

type directHolderCase struct {
	name         string
	shared, fail bool
}

func TestProtectedMemberTokenIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []memberIssueCase{
		{"group already holds operator actions", false, false, exceeds("server:backup on the installation")},
		{"expired exception", true, false, exceeds("server:backup on the installation")},
		{"group added before insert", false, true, exceeds("server:backup on the installation")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// TestProtectedMemberOperatorRoles checks the actual token service for
// each built-in role that gives an operator action through membership.
func TestProtectedMemberOperatorRoles(t *testing.T) {
	t.Parallel()
	for _, role := range access.BuiltInRoles() {
		if !slices.ContainsFunc(access.Actions(access.FamilyOperator), role.Has) {
			continue
		}
		t.Run(role.ID, func(t *testing.T) {
			t.Parallel()
			checkOperatorRole(t, role.ID)
		})
	}
}

// TestProtectedMemberDirectHolder exercises both writes with only a
// principal grant. The authority of the target cannot prove cover.
func TestProtectedMemberDirectHolder(t *testing.T) {
	t.Parallel()
	for _, tc := range []directHolderCase{
		{"only the principal grant", false, false}, {"independent membership", true, false}, {"group read fails", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// TestProtectedMemberSecondGroup gives the issuer an independent path to
// one protected group. The other group must still prevent the issue.
func TestProtectedMemberSecondGroup(t *testing.T) {
	t.Parallel()
	f := newReachFixture(t)
	ctx := t.Context()
	f.grant(t, "grt-direct", principalSubject(f.account), access.RoleTokenManager, identity.PrincipalObject(f.bare.ID))
	for _, role := range []string{access.RoleAccountAdministrator, access.RoleInstallationOperator} {
		g, err := f.principals.CreateGroup(ctx, caller(), principal.GroupInput{Name: role, Description: ""})
		if err != nil {
			t.Fatal(err)
		}
		if _, addErr := f.principals.AddMember(ctx, caller(), admin(), g.ID, f.bare.ID); addErr != nil {
			t.Fatal(addErr)
		}
		f.grant(t, "grt-"+role, access.Subject{Kind: access.SubjectGroup, ID: g.ID}, role, identity.ServerObject())
		_, err = f.createAs(ctx, as(f.account), f.bare)
		if role == access.RoleAccountAdministrator {
			checkChange(t, err, f.bare.ID, passes())
			continue
		}
		checkChange(t, err, f.bare.ID, exceeds("server:backup on the installation"))
		if !strings.Contains(err.Error(), g.ID) {
			t.Fatal("the refusal omits the second group")
		}
	}
}

func (tc memberIssueCase) prepare(t *testing.T, f *reachFixture, add func()) {
	t.Helper()
	ctx := t.Context()
	if tc.expire {
		f.grant(
			t,
			"grt-direct-operator",
			principalSubject(f.bare),
			access.RoleInstallationOperator,
			identity.ServerObject(),
		)
		at := f.clock.Now()
		expiry := at.Add(time.Minute)
		g := access.Grant{
			ID:        "grt-expiring",
			CreatedAt: at,
			CreatedBy: "admin",
			ExpiresAt: &expiry,
			Subject:   principalSubject(f.account),
			Role:      access.RoleTokenManager,
			Object:    identity.PrincipalObject(f.bare.ID),
			Condition: nil,
		}
		fence, e := storetest.GrantWrite(t, f.store, g.Object, at, access.GrantRef(g))
		if err := f.store.CreateGrant(ctx, g, fence, e, nil); err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(time.Minute)
	}
	if tc.late || tc.expire {
		svc, err := accesstoken.NewService(accesstoken.Config{
			Store:      f.store,
			Principals: f.store,
			Audit:      f.store,
			Guard:      noStepGuard(t),
			Authorizer: f.authorizerOf(t),
			Reach:      f.reach,
			Now:        f.clock.Now,
			NewID: func(prefix string) string {
				if tc.expire {
					t.Fatal("the service accepted an expired grant before the write")
				}
				add()
				return prefix + "late"
			},
			Makers:     nil,
			TempAdmins: nil,
			Logger:     nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		f.tokens = svc
	}
}

func operatorGroup(t *testing.T, f *reachFixture, role, id string) principal.Group {
	t.Helper()
	ctx := t.Context()
	group, err := f.principals.CreateGroup(ctx, caller(), principal.GroupInput{Name: "operators", Description: ""})
	if err != nil {
		t.Fatal(err)
	}
	if _, addErr := f.principals.AddMember(ctx, caller(), admin(), group.ID, id); addErr != nil {
		t.Fatal(addErr)
	}
	f.grant(t, "grt-operators", access.Subject{Kind: access.SubjectGroup, ID: group.ID}, role, identity.ServerObject())
	return group
}

func (tc directHolderCase) check(t *testing.T, issueErr error, groupID string) {
	t.Helper()
	switch {
	case tc.shared:
		if issueErr != nil {
			t.Fatal(issueErr)
		}
	case tc.fail:
		if !errors.Is(issueErr, errReachRead) || !errors.Is(issueErr, identity.ErrDenied) {
			t.Fatalf("group read failure = %v", issueErr)
		}
	default:
		if !errors.Is(issueErr, accesstoken.ErrReachExceeded) || !strings.Contains(issueErr.Error(), "server:backup") {
			t.Fatal("missing operator action refusal")
		}
		if !strings.Contains(issueErr.Error(), groupID) {
			t.Fatal("the refusal omits the protected group")
		}
	}
}

func (tc memberIssueCase) run(t *testing.T) {
	t.Helper()
	f := newReachFixture(t)
	ctx := t.Context()
	add := func() {
		if _, err := f.principals.AddMember(ctx, caller(), admin(), f.group.ID, f.bare.ID); err != nil {
			t.Fatal(err)
		}
	}
	if !tc.late && !tc.expire {
		add()
	}
	tc.prepare(t, &f, add)
	tok, err := f.createAs(ctx, as(f.account), f.bare)
	checkChange(t, err, f.bare.ID, tc.want)
	if tok.ID != "" {
		t.Fatal("the refusal returned a token")
	}
	_, count, err := f.store.ListTokens(
		ctx,
		accesstoken.Query{
			PrincipalID:    f.bare.ID,
			Limit:          1,
			At:             f.clock.Now(),
			AfterCreatedAt: time.Time{},
			AfterID:        "",
			Filter:         accesstoken.FilterAll,
			HasAfter:       false,
		},
	)
	if err != nil || count != 0 {
		t.Fatalf("tokens after refusal = %d, %v", count, err)
	}
}

func (tc directHolderCase) run(t *testing.T) {
	t.Helper()
	f := newReachFixture(t)
	ctx := t.Context()
	old, err := f.createAs(ctx, as(f.holder), f.ops)
	if err != nil {
		t.Fatal(err)
	}
	group := operatorGroup(t, &f, access.RoleInstallationOperator, f.ops.ID)
	if tc.shared {
		if _, addErr := f.principals.AddMember(ctx, caller(), admin(), group.ID, f.holder.ID); addErr != nil {
			t.Fatal(addErr)
		}
	}
	if tc.fail {
		cfg := f.reach
		cfg.Grants = failingTargetGrants{Store: f.store, id: group.ID}
		f.tokens = f.newService(t, cfg)
	}
	_, createErr := f.createAs(ctx, as(f.holder), f.ops)
	_, _, rotateErr := f.tokens.Rotate(
		ctx,
		as(f.holder),
		caller(),
		accesstoken.RotateInput{
			ID:        old.ID,
			Scope:     accesstoken.ScopeService,
			ExpiresAt: time.Time{},
			OldEndsAt: nil,
		},
	)
	for _, issueErr := range []error{createErr, rotateErr} {
		tc.check(t, issueErr, group.ID)
	}
}

func checkOperatorRole(t *testing.T, roleID string) {
	t.Helper()
	f := newReachFixture(t)
	ctx := t.Context()
	operatorGroup(t, &f, roleID, f.bare.ID)
	holder, err := access.ReachOf(ctx, f.reach, f.account.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range access.Actions(access.FamilyOperator) {
		if has, readErr := holder.Has(ctx, a, identity.ServerObject()); readErr != nil || has {
			t.Fatalf("account administrator holds %s = %t, %v", a, has, readErr)
		}
	}
	if _, err = f.createAs(ctx, as(f.account), f.bare); !errors.Is(err, accesstoken.ErrReachExceeded) {
		t.Fatalf("create = %v, want a reach refusal", err)
	}
}
