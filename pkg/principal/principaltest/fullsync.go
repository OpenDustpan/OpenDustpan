package principaltest

import (
	"context"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// fullSyncChange returns the change of the full sync setting to value through
// the settings service over the store of fx.
func fullSyncChange(t *testing.T, fx GroupClaimsFixture, value string) func(ctx context.Context) error {
	t.Helper()

	reg, err := setting.NewRegistry(principal.FullSyncSettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	svc := setting.NewService(fx.Settings, reg, nil, nil, func() time.Time { return entry().At })

	current, err := svc.Get(t.Context(), setting.InstallationScope())
	if err != nil {
		t.Fatalf("read the settings: %v", err)
	}

	return func(ctx context.Context) error {
		_, patchErr := svc.Patch(ctx, setting.InstallationScope(),
			setting.Patch{{Key: principal.SettingFullSync, Value: value, Delete: false}},
			setting.PatchRequest{Entry: entry(), IfMatch: current.Revision, Fresh: setting.FreshStepPassed})

		return patchErr
	}
}

// setFullSync sets the full sync setting of the store of fx to value.
func setFullSync(t *testing.T, fx GroupClaimsFixture, value string) {
	t.Helper()

	if err := fullSyncChange(t, fx, value)(t.Context()); err != nil {
		t.Fatalf("set full sync to %s: %v", value, err)
	}
}

// fullSyncSources are the sources that an identity provider manages.
func fullSyncSources() []principal.MembershipSource {
	return []principal.MembershipSource{
		principal.MembershipSourceClaim, principal.MembershipSourceSCIM, principal.MembershipSourceLDAP,
	}
}

// fullSyncWorld makes the groups and the mappings of each source, and turns
// full sync on.
func fullSyncWorld(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	for _, source := range fullSyncSources() {
		if source != claimSource {
			fx.Mapping.SetMapping(t, source, claimSourceID, "eng-team", engGroup)
		}
	}

	setFullSync(t, fx, "true")
}

// hasChange reports whether changes hold the key with the new value.
func hasChange(changes []audit.Change, key, value string) bool {
	return slices.ContainsFunc(changes, func(c audit.Change) bool { return c.Key == key && c.New == value })
}

// testFullSyncAdd proves that full sync opens a protected group with no trust,
// and that the entry names full sync.
func testFullSyncAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	fullSyncWorld(t, fx)

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(protectAll).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Added, []string{engGroup}) || len(res.Refused) != 0 {
		t.Fatalf("result = %+v, want grp-eng added", res)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimAdd ||
		!hasChange(got[0].Changes, principal.GroupFullSyncChangeKey, "on") ||
		!hasReason(got[0].Changes, "the group is protected") {
		t.Fatalf("entries = %+v, want one add that names full sync and the protection", got)
	}
}

// testFullSyncClosedRefused proves for each source that full sync never opens a
// group that a person closed to the identity provider.
func testFullSyncClosedRefused(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	fullSyncWorld(t, fx)
	closeGroup(t, fx)

	for _, source := range fullSyncSources() {
		n := len(auditEntries(t, fx.Store))

		res, err := fx.WithProtected(protectAll).ApplyGroupClaims(t.Context(), entry(), claimsFor(source, "eng-team"))
		if err != nil {
			t.Fatalf("ApplyGroupClaims of %s: %v", source, err)
		}

		if !slices.Equal(res.Refused, []string{engGroup}) || len(res.Added) != 0 {
			t.Fatalf("result of %s = %+v, want grp-eng refused", source, res)
		}

		got := entriesAfter(t, fx.Store, n)
		if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied ||
			!hasReason(got[0].Changes, "the group is closed to the identity provider") {
			t.Fatalf("entries of %s = %+v, want one denied entry with the closed reason", source, got)
		}
	}
}

// testFullSyncCoverRefuses proves that full sync does not lift the cover rule.
func testFullSyncCoverRefuses(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	fullSyncWorld(t, fx)

	refuse := func(context.Context, identity.Principal, string) principal.MemberCheck {
		return func(context.Context, principal.GroupReads) error { return errMemberCheck }
	}

	res, err := fx.WithCover(refuse).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{engGroup}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want grp-eng refused", res)
	}
}

// testFullSyncOffRefuses proves that a protected group refuses the add again
// after full sync is off.
func testFullSyncOffRefuses(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	fullSyncWorld(t, fx)
	setFullSync(t, fx, "false")

	res, err := fx.WithProtected(protectAll).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{engGroup}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want grp-eng refused", res)
	}
}

// testFullSyncRemovalFinal proves that full sync ends a membership in a
// protected group with no suspended row, and that a later change to off does
// not bring it back.
func testFullSyncRemovalFinal(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team", "ops-team"))
	setFullSync(t, fx, "true")

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(protectedOps).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Removed, []string{opsGroup}) || len(res.Suspended) != 0 {
		t.Fatalf("result = %+v, want grp-ops removed and not suspended", res)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRemove ||
		!hasChange(got[0].Changes, principal.GroupFullSyncChangeKey, "on") {
		t.Fatalf("entries = %+v, want one removal that names full sync", got)
	}

	setFullSync(t, fx, "false")

	if m, ok := memberOf(t, fx.Store, opsGroup); ok {
		t.Fatalf("membership = %+v, want none", m)
	}
}

// testFullSyncRace runs a claim that adds the person to a protected group while
// a person turns full sync off. An add never follows the change.
func testFullSyncRace(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	fullSyncWorld(t, fx)

	raceClaims(t, fx, fullSyncChange(t, fx, "false"), func(e *audit.Entry) bool {
		return hasChange(e.Changes, principal.SettingFullSync, "false")
	})
}
