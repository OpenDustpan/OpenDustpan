package access_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestMemberAddInTransactionCoverObeysReachSetting runs only the cover check
// that a member add runs in its write transaction, through the store. The
// check of the service before the write is not run, so the result shows the
// answer of the check in the transaction alone.
//
// The caller holds grants on the installation only. The group holds
// token-manager on an installation service that holds a grant on the
// namespace acme. The authorizer allows the grant on the service in each row:
// the service is an object of the installation. The reach of the service holds
// acme, and the grants of the caller on the installation reach acme only while
// the setting is true. When the setting is false, the check must refuse.
func TestMemberAddInTransactionCoverObeysReachSetting(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		allow bool
	}{
		{name: "the setting is true", value: "true", allow: true},
		{name: "the setting is false", value: "false", allow: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			value := tc.value
			f := newFixtureWithSettings(t, nil, reachReader{value: &value, err: nil})
			members, err := addMemberInTransaction(t, f)
			if tc.allow {
				checkReachSettingAdded(t, members, err)
				return
			}
			checkReachSettingRefused(t, members, err)
		})
	}
}

// addMemberInTransaction seeds the case of
// TestMemberAddInTransactionCoverObeysReachSetting and runs the member add
// through the store with only the check of the transaction. It returns the
// member count of the group after the add and the error of the add.
func addMemberInTransaction(t *testing.T, f *fixture) (int64, error) {
	t.Helper()

	caller := f.accountAdministrator(t, "acct")
	f.grant(t, prn("acct"), access.RoleViewer, identity.ServerObject())
	f.person(t, "bob")
	f.installationService(t, "prn-svc", "svc")
	f.grant(t, prn("svc"), access.RoleViewer, identity.NamespaceObject("acme"))
	group := f.group(t, "ops")
	f.grant(t, group, access.RoleTokenManager, identity.PrincipalObject("prn-svc"))

	mem := principal.Membership{
		AddedAt: time.Unix(0, 0), SuspendedAt: time.Time{}, GroupID: group.ID, PrincipalID: "prn-bob",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
		Pinned: false,
	}
	check := f.svc.GroupReachCheck(t.Context(), caller, group.ID)
	change := storetest.ServerChange(time.Unix(0, 0), "group:"+group.ID)
	err := f.store.AddMember(t.Context(), mem, change, check, nil)

	got, readErr := f.store.GetGroup(t.Context(), group.ID)
	if readErr != nil {
		t.Fatalf("read group: %v", readErr)
	}

	return got.MemberCount, err
}

// checkReachSettingAdded checks that addMemberInTransaction added the member.
func checkReachSettingAdded(t *testing.T, members int64, err error) {
	t.Helper()

	if err != nil || members != 1 {
		t.Fatalf("member add: %v, %d members, want the add", err, members)
	}
}

// checkReachSettingRefused checks that the cover check refused the add of
// addMemberInTransaction and that the group has no member.
func checkReachSettingRefused(t *testing.T, members int64, err error) {
	t.Helper()

	if !errors.Is(err, access.ErrEscalation) || !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("member add: %v, want the escalation refusal of the cover check", err)
	}
	if members != 0 {
		t.Fatalf("group after refused add: %d members, want 0", members)
	}
}
