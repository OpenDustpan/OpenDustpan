package storetest

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// LastingAdministratorHarness is what RunLastingAdministrator needs: a store,
// and a function that runs one statement that both SQL dialects take. The
// cases seed records that only a sign-in or a host command makes.
type LastingAdministratorHarness struct {
	Store     storetest.BreakGlassWriteStore
	Providers session.ProviderConfigStore
	Settings  setting.Store
	// Classification is the port that makes a person a service principal.
	Classification serviceclass.Store
	// SetFacts gives the store the values of the configuration.
	SetFacts func(facts signinpath.Facts)
	// ClaimTx runs fn in the transaction of a group claim sync.
	ClaimTx func(ctx context.Context, e audit.Entry, fn func(groupclaims.Tx) error) error
	// ExecForTest runs one statement.
	ExecForTest func(t *testing.T, statement string)
}

// The persons of the cases: keeperID can always sign in, otherID has the state
// of the case.
const (
	keeperID = "prn-keeper"
	otherID  = "prn-other"
)

// caseTime is the time of each write of the cases.
func caseTime() time.Time {
	return time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC)
}

// lastingCase is one state of the second site administrator. refused tells
// whether the disable of the first one is then refused.
type lastingCase struct {
	seed    func(t *testing.T, h LastingAdministratorHarness)
	name    string
	refused bool
}

// lastingCases returns the states of the second site administrator.
func lastingCases() []lastingCase {
	return slices.Concat(
		lastingPersonCases(), lastingModeCases(), lastingBreakGlassCases(), lastingGrantCases(), lastingLocalCases(),
		lastingDamagedCases(),
	)
}

// lastingDamagedCases are the cases of a stored provider with damage. It signs
// nobody in, and while it is enabled it keeps the password sign-in off.
func lastingDamagedCases() []lastingCase {
	zoe := seedOther("corp:zoe", false)
	password := seeds(seedOther("local:other", false), seedLocalUser("$argon2id$v=19$test"))
	cases := []lastingCase{}

	for _, mode := range providerKinds() {
		cases = append(cases, lastingCase{
			name: "a person of a sound provider of the kind " + string(mode), refused: false,
			seed: seeds(zoe, seedProviderOf(mode, true)),
		}, lastingCase{
			name: "a person of an enabled damaged provider of the kind " + string(mode), refused: true,
			seed: seeds(zoe, seedProviderOf(mode, true), seedDamage(corp)),
		})
	}

	return append(cases, []lastingCase{
		{
			name: "a person of a damaged provider beside a sound one", refused: true,
			seed: seeds(zoe, seedProviderAs("spare", session.ModeOIDC, true), seedProvider(true), seedDamage(corp)),
		},
		{
			name: "a person of a sound provider beside a damaged one", refused: false,
			seed: seeds(zoe, seedProvider(true), seedDamaged(session.ModeOIDC, true)),
		},
		{
			name: "a local user with a password beside an enabled damaged provider", refused: true,
			seed: seeds(seedDamaged(session.ModeOIDC, true), password),
		},
		{
			name: "a local user with a password beside a disabled damaged provider", refused: false,
			seed: seeds(password, seedDamaged(session.ModeOIDC, false)),
		},
		{
			name: "a local user with a passkey beside an enabled damaged provider", refused: false,
			seed: seeds(password, seedPasskey, seedDamaged(session.ModeOIDC, true)),
		},
	}...)
}

// lastingPersonCases are the cases of a person of an identity provider and of a
// temporary administrator.
func lastingPersonCases() []lastingCase {
	zoe := seeds(seedOther("corp:zoe", false), seedProvider(true))

	return []lastingCase{
		{name: "a person of a provider that does not exist", refused: true, seed: seedOther("corp:zoe", false)},
		{
			name: "a person of a provider of the configuration", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedFacts("", "okta", corp)),
		},
		{
			name: "a person of a provider whose ID is a part of a configured one", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedFacts("", "corp2", "acorp")),
		},
		{
			name: "a person of the configuration beside a disabled provider with the ID", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedFacts("", corp), seedProvider(false)),
		},
		{
			name: "a subject with no provider", refused: true,
			seed: seeds(seedOther("zoe", false), seedFacts("", "zoe", corp)),
		},
		{name: "a local subject with no local user", refused: true, seed: seedOther("local:gone", false)},
		{name: "the person of the dev sign-in", refused: true, seed: seedOther("dev:zoe", false)},
		{
			name: "a person of an enabled provider", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedProvider(true)),
		},
		{
			name: "a person of a disabled provider", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedProvider(false)),
		},
		{
			name: "a person of another provider with a longer ID", refused: true,
			seed: seeds(seedOther("corp2:zoe", false), seedProvider(true)),
		},
		{
			name: "a person of a disabled provider with a passkey", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedProvider(false), seedPasskey),
		},
		{
			name: "a temporary administrator", refused: true,
			seed: seeds(zoe, seedExec(`INSERT INTO temp_admins
				(principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
				VALUES ('prn-other', 'corp:zoe', 9000000000000, 1, 'host', 'recovery')`)),
		},
		{
			name: "a role with an end", refused: true,
			seed: seeds(zoe, seedExec(
				`UPDATE grants SET expires_at_ms = 9000000000000 WHERE subject_id = 'prn-other'`,
			)),
		},
		{
			name: "a role with a condition", refused: true,
			seed: seeds(zoe, seedExec(
				`UPDATE grants SET condition = '{}' WHERE subject_id = 'prn-other'`,
			)),
		},
		{
			name: "a role through a group", refused: false,
			seed: seeds(zoe, seedGroupRole),
		},
		{
			name: "a role through a group with an end", refused: true,
			seed: seeds(zoe, seedGroupRole, seedExec(
				`UPDATE grants SET expires_at_ms = 9000000000000 WHERE subject_kind = 'group'`,
			)),
		},
	}
}

// lastingModeCases are the cases of a person of a stored provider that is not in
// the OIDC mode.
func lastingModeCases() []lastingCase {
	return []lastingCase{
		{
			name: "a person of an enabled CAS server", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedCASProvider(true)),
		},
		{
			name: "a person of a disabled CAS server", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedCASProvider(false)),
		},
		{
			name: "a person of an enabled trusted header", refused: false,
			seed: seeds(seedOther("corp:zoe", false), seedHeaderProvider(true)),
		},
		{
			name: "a person of a disabled trusted header", refused: true,
			seed: seeds(seedOther("corp:zoe", false), seedHeaderProvider(false)),
		},
	}
}

// lastingBreakGlassCases are the cases of a break-glass account.
func lastingBreakGlassCases() []lastingCase {
	return []lastingCase{
		{
			name: "a break-glass account with a password and no passkey", refused: true,
			seed: seeds(seedOther("local:other", true), seedLocalUser("$argon2id$v=19$test")),
		},
		{
			name: "a break-glass account with the subject of an enabled provider", refused: true,
			seed: seeds(seedOther("corp:zoe", true), seedProvider(true)),
		},
		{name: "a break-glass account with no passkey", refused: true, seed: seedOther("local:other", true)},
		{
			name: "a break-glass account with a passkey", refused: false,
			seed: seeds(seedOther("local:other", true), seedPasskey),
		},
		{
			name: "a break-glass account with a suspended passkey", refused: true,
			seed: seeds(seedOther("local:other", true), seedPasskey, seedExec(
				`UPDATE passkeys SET suspended_at_ms = 1 WHERE principal_id = 'prn-other'`,
			)),
		},
	}
}

// lastingGrantCases are the cases of a person who can sign in and holds two
// grants: the role with an end, and a grant that does not make the person a
// lasting site administrator.
func lastingGrantCases() []lastingCase {
	ending := seeds(seedOther("corp:zoe", false), seedProvider(true), seedExec(
		`UPDATE grants SET expires_at_ms = 9000000000000 WHERE subject_id = 'prn-other'`,
	))
	group := seeds(ending, seedExec(`INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
		VALUES ('grp-admins', 'admins', 'admins', 1, 1)`),
		seedGrant("site-administrator", "installation", "group", "grp-admins"))
	member := seedExec(`INSERT INTO group_members (group_id, principal_id, added_at_ms)
		VALUES ('grp-admins', 'prn-other', 1)`)
	second := func(role, kind string) func(*testing.T, LastingAdministratorHarness) {
		return seeds(ending, seedGrant(role, kind, "principal", otherID))
	}

	return []lastingCase{
		{name: "another role with no end", refused: true, seed: second("viewer", "installation")},
		{name: "the role with no end on a namespace", refused: true, seed: second("site-administrator", "namespace")},
		{
			name: "a revoked role with no end", refused: true,
			seed: seeds(
				seedOther("corp:zoe", false), seedProvider(true),
				seedExec(`UPDATE grants SET revoked_at_ms = 2 WHERE subject_id = 'prn-other'`),
				seedGrant("site-administrator", "installation", "principal", otherID),
				seedExec(`UPDATE grants SET expires_at_ms = 9000000000000 WHERE id = 'grt-second'`),
			),
		},
		{name: "a second role through a group", refused: false, seed: seeds(group, member)},
		{
			name: "a second role through an ended membership", refused: true,
			seed: seeds(group, member, seedExec(`UPDATE group_members SET removed_at_ms = 2`)),
		},
		{
			name: "a second role through a suspended membership", refused: true,
			seed: seeds(group, member, seedExec(`UPDATE group_members SET state = 'suspended', suspended_at_ms = 2`)),
		},
		{
			name: "a second role through a deleted group", refused: true,
			seed: seeds(group, member, seedExec(`UPDATE principal_groups SET deleted_at_ms = 2`)),
		},
	}
}

// lastingLocalCases are the cases of a local user.
func lastingLocalCases() []lastingCase {
	password := seeds(seedOther("local:other", false), seedLocalUser("$argon2id$v=19$test"))

	return []lastingCase{
		{name: "a local user with a password", refused: false, seed: password},
		{
			name: "a local user with a password while the password sign-in is off", refused: true,
			seed: seeds(password, seedPasswordSignIn("false")),
		},
		{
			name: "a local user with a password while a provider turns the password sign-in off", refused: true,
			seed: seeds(seedProvider(true), password),
		},
		{
			name: "a local user with a password while the password sign-in is on beside a provider", refused: true,
			seed: seeds(seedProvider(true), password, seedPasswordSignIn("true")),
		},
		{
			name: "a local user with a password beside a provider of the configuration", refused: true,
			seed: seeds(password, seedFacts("", corp)),
		},
		{
			name: "a local user with a password and the static value false", refused: true,
			seed: seeds(password, seedFacts("false"), seedPasswordSignIn("true")),
		},
		{
			name: "a local user with a password and the static value true over a stored false", refused: false,
			seed: seeds(password, seedFacts("true"), seedPasswordSignIn("false")),
		},
		{
			name: "a local user beside a provider of the configuration with the ID local", refused: true,
			seed: seeds(password, seedFacts("", "local")),
		},
		{
			name: "the demo user with a password", refused: true,
			seed: seeds(password, seedExec(`UPDATE local_users SET demo = (1 = 1) WHERE id = 'lus-other'`)),
		},
		{
			name: "the demo user with a passkey", refused: true,
			seed: seeds(password, seedPasskey, seedPasswordSignIn("false"),
				seedExec(`UPDATE local_users SET demo = (1 = 1) WHERE id = 'lus-other'`)),
		},
		{
			name: "a local user with a password and an empty static value over a stored false", refused: false,
			seed: seeds(password, seedEmptyStaticValue, seedPasswordSignIn("false")),
		},
		{
			name: "a local user with no password and no passkey", refused: true,
			seed: seeds(seedOther("local:other", false), seedLocalUser("")),
		},
		{
			name: "a local user with a passkey while the password sign-in is off", refused: false,
			seed: seeds(seedOther("local:other", false), seedLocalUser(""), seedPasskey, seedPasswordSignIn("false")),
		},
	}
}

// RunLastingAdministrator proves who counts as the site administrator that
// must remain: a person who can sign in and whose role has no end.
func RunLastingAdministrator(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, tc := range lastingCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seedKeeper(t, h)
			tc.seed(t, h)

			err := disableAdministrator(t, h, keeperID)
			if tc.refused != errors.Is(err, access.ErrLastSiteAdministrator) || (!tc.refused && err != nil) {
				t.Fatalf("disable of the first administrator = %v, want refused %v", err, tc.refused)
			}

			got, err := h.Store.GetPrincipal(t.Context(), keeperID)
			if err != nil || got.DisabledAt.IsZero() != tc.refused {
				t.Fatalf("first administrator = %+v, %v, want enabled %v", got, err, tc.refused)
			}
		})
	}

	t.Run("with no lasting administrator, the end of one of two holders passes", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		seedAdministrator(t, h, keeperID, "corp:keeper", false)
		seedOther("corp:zoe", false)(t, h)
		h.ExecForTest(t, `UPDATE grants SET expires_at_ms = 9000000000000`)

		if err := disableAdministrator(t, h, keeperID); err != nil {
			t.Fatalf("disable of one of two holders: %v", err)
		}

		if err := disableAdministrator(t, h, otherID); !errors.Is(err, access.ErrLastSiteAdministrator) {
			t.Fatalf("disable of the last holder = %v, want access.ErrLastSiteAdministrator", err)
		}
	})
}

// lastAdministratorRecords reads the records of the temporary administrators.
type lastAdministratorRecords interface {
	tempadmin.Store
	tempadmin.LastAdministratorReader
}

// RunLastingAdministratorWarning proves that the warning before the last site
// administrator expires uses the same rule as the refusal: for each state of
// the second administrator, the record of a temporary administrator is listed
// when the state does not count. The record ends after each end of the cases.
func RunLastingAdministratorWarning(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, tc := range lastingCases() {
		t.Run("warning: "+tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			reader, ok := h.Store.(lastAdministratorRecords)
			if !ok {
				t.Fatal("the store does not list the last site administrators that expire")
			}

			seedAdministrator(t, h, "prn-temp", "temp", false)
			h.ExecForTest(
				t,
				`INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
				VALUES ('prn-temp', 'temp', 9100000000000, 1, 'host', 'recovery')`,
			)
			tc.seed(t, h)

			record, err := reader.GetTempAdmin(t.Context(), "prn-temp")
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}

			records, err := reader.ListLastSiteAdministratorExpiries(
				t.Context(), record.ExpiresAt.Add(-time.Second), record.ExpiresAt,
			)
			if err != nil {
				t.Fatalf("list the last site administrators that expire: %v", err)
			}

			if listed := len(records) == 1 && records[0].PrincipalID == "prn-temp"; listed != tc.refused {
				t.Fatalf("records = %+v, want the temporary administrator listed %v", records, tc.refused)
			}
		})
	}
}

// lastingWrite is one write that can take the last site administrator: the first
// administrator holds the role through the group grp-keepers when viaGroup is
// true.
type lastingWrite struct {
	run      func(t *testing.T, h LastingAdministratorHarness) error
	name     string
	viaGroup bool
}

// keepersID is the group that gives the first administrator the role.
const keepersID = "grp-keepers"

// claimWrite returns a write that runs in the transaction of a group claim
// sync.
func claimWrite(
	write func(ctx context.Context, tx groupclaims.Tx) error,
) func(*testing.T, LastingAdministratorHarness) error {
	return func(t *testing.T, h LastingAdministratorHarness) error {
		t.Helper()

		e := storetest.ServerChange(caseTime(), "group:"+keepersID)

		return h.ClaimTx(t.Context(), e, func(tx groupclaims.Tx) error {
			return write(t.Context(), tx)
		})
	}
}

// lastingWrites returns each write that takes a site administrator in the
// store, but for the writes of a break-glass account, which
// lastingBreakGlassWrites returns.
func lastingWrites() []lastingWrite {
	const group = keepersID

	return []lastingWrite{
		{name: "disable of a principal", viaGroup: false, run: func(t *testing.T, h LastingAdministratorHarness) error {
			t.Helper()

			return disableAdministrator(t, h, keeperID)
		}},
		{name: "delete of a principal", viaGroup: false, run: func(t *testing.T, h LastingAdministratorHarness) error {
			t.Helper()

			return h.Store.DeletePrincipal(
				t.Context(),
				keeperID,
				storetest.ServerChange(caseTime(), "principal:"+keeperID),
			)
		}},
		{name: "revoke of a grant", viaGroup: false, run: func(t *testing.T, h LastingAdministratorHarness) error {
			t.Helper()

			fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

			return h.Store.RevokeGrant(
				t.Context(),
				"grt-"+keeperID,
				fence,
				storetest.ServerChange(caseTime(), "grant:grt-"+keeperID),
				nil,
			)
		}},
		{name: "delete of a group", viaGroup: true, run: func(t *testing.T, h LastingAdministratorHarness) error {
			t.Helper()

			return h.Store.DeleteGroup(t.Context(), group, storetest.ServerChange(caseTime(), "group:"+group))
		}},
		{name: "end of a membership", viaGroup: true, run: func(t *testing.T, h LastingAdministratorHarness) error {
			t.Helper()

			return h.Store.RemoveMember(
				t.Context(),
				group,
				keeperID,
				storetest.ServerChange(caseTime(), principal.MemberRef(group, keeperID)),
			)
		}},
		{name: "end of a membership by a group claim", viaGroup: true, run: claimWrite(
			func(ctx context.Context, tx groupclaims.Tx) error {
				_, err := tx.EndMember(ctx, group, keeperID, caseTime())

				return err
			},
		)},
		{name: "suspension of a membership by a group claim", viaGroup: true, run: claimWrite(
			func(ctx context.Context, tx groupclaims.Tx) error {
				_, err := tx.SuspendMember(ctx, group, keeperID, caseTime())

				return err
			},
		)},
	}
}

// lastingBreakGlassWrites returns the disable and the delete of the break-glass
// account keeperID. The rule of the last break-glass account needs one other
// enabled account and no passkey of it, so only the count of the site
// administrators keeps a person who can sign in.
func lastingBreakGlassWrites() []lastingWrite {
	const actor = principal.NoticeActorBootstrap

	notices := func(t *testing.T, h LastingAdministratorHarness) principal.BreakGlassNoticeStore {
		t.Helper()

		port, ok := h.Store.(principal.BreakGlassNoticeStore)
		if !ok {
			t.Fatal("the store has no notices of the break-glass accounts")
		}

		return port
	}

	return []lastingWrite{
		{name: "disable of a break-glass account", viaGroup: false, run: func(
			t *testing.T, h LastingAdministratorHarness,
		) error {
			t.Helper()

			n, err := principal.BreakGlassDisableNotice(keeperID, actor, actor, caseTime())
			if err != nil {
				t.Fatalf("notice of the disable: %v", err)
			}

			return notices(t, h).DisableBreakGlassWithNotice(
				t.Context(), keeperID, storetest.ServerChange(caseTime(), "principal:"+keeperID), n,
			)
		}},
		{name: "delete of a break-glass account", viaGroup: false, run: func(
			t *testing.T, h LastingAdministratorHarness,
		) error {
			t.Helper()

			n, err := principal.BreakGlassDeleteNotice(keeperID, actor, actor, caseTime())
			if err != nil {
				t.Fatalf("notice of the delete: %v", err)
			}

			return notices(t, h).DeleteBreakGlassWithNotice(
				t.Context(), keeperID, storetest.ServerChange(caseTime(), "principal:"+keeperID), n,
			)
		}},
	}
}

// runLastingBreakGlassWrites proves that the disable and the delete of the one
// break-glass account with a passkey count with the facts of the configuration.
// Another break-glass account is enabled and has no passkey.
func runLastingBreakGlassWrites(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, w := range lastingBreakGlassWrites() {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seedAdministrator(t, h, keeperID, "local:keeper", true)
			addPasskey(t, h, keeperID)
			seedAdministrator(t, h, "prn-spare", "local:spare", true)
			seedOther("corp:zoe", false)(t, h)

			wantLastingWrite(t, h, w)
		})
	}
}

// RunLastingAdministratorWrites proves that each write counts with the facts of
// the configuration: it is refused while the second administrator cannot sign
// in, and passes when the configuration has the identity provider of that
// person.
func RunLastingAdministratorWrites(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, w := range lastingWrites() {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			seedKeeper(t, h)
			seedOther("corp:zoe", false)(t, h)

			if w.viaGroup {
				h.ExecForTest(t, `INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
					VALUES ('grp-keepers', 'keepers', 'keepers', 1, 1)`)
				h.ExecForTest(t, `INSERT INTO group_members (group_id, principal_id, added_at_ms)
					VALUES ('grp-keepers', 'prn-keeper', 1)`)
				h.ExecForTest(
					t,
					`UPDATE grants SET subject = 'group:grp-keepers', subject_kind = 'group', subject_id = 'grp-keepers'
					WHERE subject_id = 'prn-keeper'`,
				)
			}

			wantLastingWrite(t, h, w)
		})
	}

	runLastingBreakGlassWrites(t, newHarness)

	t.Run("classification at a sign-in", func(t *testing.T) {
		t.Parallel()
		runLastingClassification(t, newHarness(t))
	})
}

// runLastingClassification proves that the classification of a person counts with
// the facts of the configuration. No rule changes a local user, so the first
// administrator is a person of the identity provider okta.
func runLastingClassification(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	const subject = "okta:keeper"

	seedAdministrator(t, h, keeperID, subject, false)
	seedOther("corp:zoe", false)(t, h)
	seedFacts("", "okta")(t, h)

	glob, err := serviceclass.NewGlob("svc-*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	rule, err := serviceclass.CreateRule(serviceclass.RuleWrite{
		At: caseTime(), Glob: glob, OwnerID: "", Existing: serviceclass.ExistingSkip,
	}, "admin")
	if err != nil {
		t.Fatalf("rule: %v", err)
	}

	e := storetest.ServerChange(caseTime(), serviceclass.RuleRef(rule.ID()))
	if _, err = h.Classification.CreateClassificationRule(t.Context(), rule, e); err != nil {
		t.Fatalf("create the rule: %v", err)
	}

	wantLastingWrite(t, h, lastingWrite{
		name: "classification at a sign-in", viaGroup: false,
		run: func(t *testing.T, h LastingAdministratorHarness) error {
			t.Helper()

			try := serviceclass.Attempt{At: caseTime(), By: "system:sign-in", Username: "svc-keeper"}
			_, signInErr := h.Classification.ClassifyOnSignIn(
				t.Context(), subject, try, serviceclass.DecideSignIn,
				storetest.ServerChange(caseTime(), "principal:"+keeperID),
			)

			return signInErr
		},
	})

	got, err := h.Store.GetPrincipal(t.Context(), keeperID)
	if err != nil || got.Kind != principal.KindService {
		t.Errorf("first administrator = %+v, %v, want a service principal", got, err)
	}
}

// RunSignInFactsInParallel checks that a server can give the store its
// configuration while another server uses the store. Each count then uses the
// old or the new values. The race detector finds a value with no
// synchronization.
func RunSignInFactsInParallel(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	const rounds = 20

	h := newHarness(t)
	seedKeeper(t, h)
	seedOther("corp:zoe", false)(t, h)

	var wg sync.WaitGroup

	wg.Go(func() {
		for range rounds {
			h.SetFacts(signinpath.NewFacts([]string{corp}, nil))
			h.SetFacts(signinpath.NewFacts(nil, nil))
		}
	})

	// The keeper is the last administrator only while the provider is not known.
	for range rounds {
		err := disableAdministrator(t, h, keeperID)
		if err != nil && !errors.Is(err, access.ErrLastSiteAdministrator) {
			t.Errorf("disable the keeper: %v, want nil or access.ErrLastSiteAdministrator", err)
		}

		if err == nil {
			h.ExecForTest(t, `UPDATE principals SET disabled_at_ms = NULL WHERE id = 'prn-keeper'`)
		}
	}

	wg.Wait()

	h.SetFacts(signinpath.NewFacts([]string{corp}, nil))

	if err := disableAdministrator(t, h, keeperID); err != nil {
		t.Errorf("disable the keeper with the last values: %v, want nil", err)
	}
}

// wantLastingWrite runs w two times: with no provider of the second
// administrator, where the store refuses it, and with that provider in the
// configuration, where it passes.
func wantLastingWrite(t *testing.T, h LastingAdministratorHarness, w lastingWrite) {
	t.Helper()

	if err := w.run(t, h); !errors.Is(err, access.ErrLastSiteAdministrator) {
		t.Fatalf("with no provider of the second administrator = %v, want access.ErrLastSiteAdministrator", err)
	}

	seedFacts("", corp)(t, h)

	if err := w.run(t, h); err != nil {
		t.Fatalf("with the provider of the second administrator: %v", err)
	}
}

// disableAdministrator disables the person id with no check of the caller.
func disableAdministrator(t *testing.T, h LastingAdministratorHarness, id string) error {
	t.Helper()

	return h.Store.DisablePrincipal(t.Context(), id, storetest.ServerChange(caseTime(), "principal:"+id))
}

// seeds runs each seed in order.
func seeds(all ...func(*testing.T, LastingAdministratorHarness)) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		for _, seed := range all {
			seed(t, h)
		}
	}
}

// seedKeeper makes the first site administrator: a local user with a passkey,
// who can sign in with each configuration.
func seedKeeper(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	seedAdministrator(t, h, keeperID, "local:keeper", false)
	h.ExecForTest(t, `INSERT INTO local_users (id, principal_id, user_name, password_hash, created_by, created_at_ms)
		VALUES ('lus-keeper', 'prn-keeper', 'keeper', '', 'admin', 1)`)
	addPasskey(t, h, keeperID)
}

// seedFacts gives the store the providers and the static value of the password
// sign-in of the configuration. An empty static value is no static value.
func seedFacts(static string, providers ...string) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		if static == "" {
			h.SetFacts(signinpath.NewFacts(providers, nil))

			return
		}

		h.SetFacts(signinpath.NewFacts(providers, &static))
	}
}

// seedEmptyStaticValue gives the store an empty static value of the password
// sign-in.
func seedEmptyStaticValue(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	empty := ""
	h.SetFacts(signinpath.NewFacts(nil, &empty))
}

// seedGrant stores the grant grt-second with no end.
func seedGrant(role, kind, subjectKind, subject string) func(*testing.T, LastingAdministratorHarness) {
	// One subject has one active grant of a role on a target.
	suffix := ""
	if kind != "installation" {
		suffix = ":" + kind
	}

	return seedExec(`INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind,
			namespace, created_at_ms, created_by)
		SELECT 'grt-second', '` + subjectKind + `:` + subject + `', '` + subjectKind + `', '` + subject + `', '` + role +
		`', object, target || '` + suffix + `', '` + kind + `', namespace, 1, 'admin' FROM grants WHERE id = 'grt-prn-other'`)
}

// seedOther makes the second site administrator.
func seedOther(subject string, breakGlass bool) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()
		seedAdministrator(t, h, otherID, subject, breakGlass)
	}
}

// seedExec runs one statement.
func seedExec(statement string) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()
		h.ExecForTest(t, statement)
	}
}

// seedAdministrator makes the person id with the role site-administrator.
func seedAdministrator(t *testing.T, h LastingAdministratorHarness, id, subject string, breakGlass bool) {
	t.Helper()

	p := principal.Principal{
		CreatedAt:   caseTime(),
		UpdatedAt:   caseTime(),
		DisabledAt:  time.Time{},
		ID:          id,
		Subject:     subject,
		DisplayName: id,
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  breakGlass,
	}

	if err := h.Store.CreatePrincipal(t.Context(), p, storetest.ServerChange(caseTime(), "principal:"+id)); err != nil {
		t.Fatalf("create the person %q: %v", id, err)
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: caseTime(), Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleSiteAdministrator, CreatedBy: adminSubject,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	err := h.Store.CreateGrant(t.Context(), grant, fence, storetest.ServerChange(caseTime(), "grant:grt-"+id), nil)
	if err != nil {
		t.Fatalf("give %q the role: %v", id, err)
	}
}

// seedGroupRole moves the role of the second administrator to a group that
// holds the person as its one member.
func seedGroupRole(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	for _, statement := range []string{
		`INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
			VALUES ('grp-admins', 'admins', 'admins', 1, 1)`,
		`INSERT INTO group_members (group_id, principal_id, added_at_ms) VALUES ('grp-admins', 'prn-other', 1)`,
		`UPDATE grants SET subject = 'group:grp-admins', subject_kind = 'group', subject_id = 'grp-admins'
			WHERE subject_id = 'prn-other'`,
	} {
		h.ExecForTest(t, statement)
	}
}

// seedPasskey gives the second administrator a passkey.
func seedPasskey(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()
	addPasskey(t, h, otherID)
}

// addPasskey gives the person id a passkey.
func addPasskey(t *testing.T, h LastingAdministratorHarness, id string) {
	t.Helper()

	key := mfa.Passkey{
		CreatedAt: caseTime(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-" + id, PersonID: id,
		Name: "laptop", CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(), Transports: nil,
		AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	_, addErr := h.Store.AddPasskey(
		t.Context(),
		key,
		0,
		storetest.ServerChange(caseTime(), "passkey:pky-"+id),
	)
	if addErr != nil {
		t.Fatalf("add the passkey: %v", addErr)
	}
}

// seedLocalUser makes the second administrator a local user with the password
// hash hash, or with no password for an empty one.
func seedLocalUser(hash string) func(*testing.T, LastingAdministratorHarness) {
	return seedExec(`INSERT INTO local_users (id, principal_id, user_name, password_hash, created_by, created_at_ms)
		VALUES ('lus-other', 'prn-other', 'other', '` + hash + `', 'admin', 1)`)
}

// seedPasswordSignIn stores the setting of the password sign-in.
func seedPasswordSignIn(value string) func(*testing.T, LastingAdministratorHarness) {
	return seedExec(`INSERT INTO settings (scope_id, key, value, updated_at_ms)
		VALUES ('@server', 'signIn.localPassword.enabled', '` + value + `', 1)`)
}

// seedProvider stores the identity provider corp in the OIDC mode.
func seedProvider(enabled bool) func(*testing.T, LastingAdministratorHarness) {
	return seedProviderIn(enabled, func(*session.ProviderConfig) {})
}

// seedCASProvider stores the identity provider corp in the CAS mode.
func seedCASProvider(enabled bool) func(*testing.T, LastingAdministratorHarness) {
	return seedProviderIn(enabled, setCASProvider)
}

func setCASProvider(p *session.ProviderConfig) {
	p.Mode, p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = session.ModeCAS, "", "", nil, nil
	p.CASServerURL, p.CASSubjectAttribute = "https://cas.example/cas", "employeeNumber"
}

// seedHeaderProvider stores the identity provider corp in the header mode.
func seedHeaderProvider(enabled bool) func(*testing.T, LastingAdministratorHarness) {
	return seedProviderIn(enabled, setHeaderProvider)
}

func setHeaderProvider(p *session.ProviderConfig) {
	p.Mode, p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = session.ModeHeader, "", "", nil, nil
	p.HeaderPreset, p.HeaderName = session.HeaderPresetAWSALB, "X-Amzn-Oidc-Data"
	p.HeaderIssuer, p.HeaderClientID = "https://idp.example", "app"
	p.HeaderKeyURL = "https://public-keys.auth.elb.eu-west-1.amazonaws.com/"
	p.HeaderSignerARN = "arn:aws:elasticloadbalancing:eu-west-1:111122223333:loadbalancer/app/test/50dc6c495c0c9188"
	p.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}
}

// seedProviderIn stores the identity provider corp with the settings of its
// mode, which set makes.
func seedProviderIn(
	enabled bool, set func(p *session.ProviderConfig),
) func(*testing.T, LastingAdministratorHarness) {
	return func(t *testing.T, h LastingAdministratorHarness) {
		t.Helper()

		p := corpProvider(enabled)
		set(&p)

		if err := p.Validate(); err != nil {
			t.Fatalf("the provider %q: %v", p.ID, err)
		}

		err := h.Providers.CreateProviderConfig(
			t.Context(),
			p,
			storetest.ServerChange(caseTime(), "sign-in-provider:"+p.ID), allowReach,
		)
		if err != nil {
			t.Fatalf("create the provider %q: %v", p.ID, err)
		}
	}
}

// corpProvider returns the identity provider corp.
func corpProvider(enabled bool) session.ProviderConfig {
	const id = corp

	return session.ProviderConfig{
		CreatedAt:    caseTime(),
		UpdatedAt:    caseTime(),
		ID:           id,
		Mode:         session.ModeOIDC,
		Issuer:       "https://" + id + ".idp.example",
		DisplayName:  id,
		ClientID:     "dustpan",
		SealedSecret: []byte("sealed"),
		Scopes:       []string{"profile"},
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		},
		CASServerURL:        "",
		CASSubjectAttribute: "",
		HeaderPreset:        "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "", HeaderKeyURL: "",
		HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil, Unreadable: nil,
		Version:    1,
		AutoCreate: true,
		Enabled:    enabled, Directory: nil,
	}
}

// createCorp stores the identity provider corp.
func createCorp(t *testing.T, h LastingAdministratorHarness, enabled bool) error {
	t.Helper()

	return h.Providers.CreateProviderConfig(
		t.Context(), corpProvider(enabled), storetest.ServerChange(caseTime(), "sign-in-provider:corp"), allowReach,
	)
}
