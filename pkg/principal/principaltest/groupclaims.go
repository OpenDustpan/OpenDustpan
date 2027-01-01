package principaltest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// Names and IDs that the cases of the group claims use.
const (
	claimSource   = principal.MembershipSourceClaim
	claimSourceID = "oidc-1"
	otherSourceID = "oidc-2"
	claimPerson   = "prn-claim"
	engGroup      = "grp-eng"
	opsGroup      = "grp-ops"
)

// GroupMapperFixture is an implementation of principal.GroupMapper over a
// fresh store, with a way to set the mapping of a source.
type GroupMapperFixture struct {
	// Mapper is the implementation under test.
	Mapper principal.GroupMapper
	// Store is the store of the principals and the groups. It also keeps the
	// audit log, so that a case can read the entries.
	Store principal.Store
	// SetMapping stores the mapping of value to the group IDs for the
	// source and the source ID, in the form that the implementation uses.
	SetMapping func(t *testing.T, source principal.MembershipSource, sourceID, value string, groupIDs ...string)
	// NamespacePrincipal makes a principal of a namespace and returns its
	// ID. The groups of the installation are not in its home.
	NamespacePrincipal func(t *testing.T) string
	// BreakReads makes each later read of the mappings fail.
	BreakReads func(t *testing.T)
}

// RunGroupMapper runs the conformance suite of a principal.GroupMapper. The
// cases hold for each form of a mapping. They use the explicit map from a
// value to a group.
func RunGroupMapper(t *testing.T, fixture func(t *testing.T) GroupMapperFixture) {
	t.Helper()

	cases := []struct {
		name string
		test func(t *testing.T, fx GroupMapperFixture)
	}{
		{"AMappedValueReturnsItsGroups", testMapperReturnsGroups},
		{"AValueCanMapToMoreThanOneGroup", testMapperMoreThanOneGroup},
		{"AnUnmappedValueHasNoKey", testMapperUnmappedHasNoKey},
		{"ASourceWithNoMappingIsErrNoGroupMapping", testMapperNoMapping},
		{"TheMappingOfOneSourceIDNeverAppliesToAnother", testMapperOtherSourceID},
		{"TheMappingOfOneSourceNeverAppliesToAnother", testMapperOtherSource},
		{"AGroupOfAnotherHomeIsNeverReturned", testMapperOtherHome},
		{"AGroupRenameDoesNotChangeTheMapping", testMapperRename},
		{"ANewGroupDoesNotJoinAMapping", testMapperNewGroup},
		{"ADeletedGroupIsNeverReturned", testMapperDeletedGroup},
		{"AValueThatDiffersOnlyInCaseIsAnotherValue", testMapperCase},
		{"AFailedReadIsAnErrorAndNotAnEmptyMapping", testMapperFailedRead},
		{"AValueThatIsSQLTextMapsToNothing", testMapperSQLText},
		{"AHostileValueIsErrInvalidAtTheMapper", testMapperHostileValue},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, fixture(t))
		})
	}
}

// mapperWorld makes a person and the groups "eng" and "ops" for a mapper
// case.
func mapperWorld(t *testing.T, s principal.Store) string {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal(claimPerson, "alice", principal.KindPerson))
	mustCreateGroup(t, s, newGroup(engGroup, "eng"))
	mustCreateGroup(t, s, newGroup(opsGroup, "ops"))

	return claimPerson
}

// mapFrom names the source and the source ID that a mapper case asks.
type mapFrom struct {
	source   principal.MembershipSource
	sourceID string
}

// claimFrom returns the source and the source ID of the cases.
func claimFrom() mapFrom {
	return mapFrom{source: claimSource, sourceID: claimSourceID}
}

func mapGroups(
	t *testing.T, fx GroupMapperFixture, pid string, from mapFrom, values ...string,
) (map[string][]string, error) {
	t.Helper()

	return fx.Mapper.MapGroups(t.Context(), pid, from.source, from.sourceID, values)
}

func wantMapping(t *testing.T, got, want map[string][]string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("mapping = %v, want %v", got, want)
	}

	for k, w := range want {
		g := slices.Clone(got[k])
		slices.Sort(g)
		slices.Sort(w)

		if !slices.Equal(g, w) {
			t.Fatalf("mapping[%q] = %v, want %v", k, g, w)
		}
	}
}

func testMapperReturnsGroups(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	wantMapping(t, got, map[string][]string{"eng-team": {eng}})
}

func testMapperMoreThanOneGroup(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng, ops := mapperWorld(t, fx.Store), engGroup, opsGroup
	fx.SetMapping(t, claimSource, claimSourceID, "staff", eng, ops)

	got, err := mapGroups(t, fx, pid, claimFrom(), "staff")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	wantMapping(t, got, map[string][]string{"staff": {eng, ops}})
}

func testMapperUnmappedHasNoKey(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team", "unknown")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	if _, ok := got["unknown"]; ok {
		t.Fatalf("mapping = %v, want no key for the unmapped value", got)
	}

	wantMapping(t, got, map[string][]string{"eng-team": {eng}})
}

func testMapperNoMapping(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid := mapperWorld(t, fx.Store)

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team")
	wantErr(t, "MapGroups with no mapping", err, principal.ErrNoGroupMapping)

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want none", got)
	}
}

func testMapperOtherSourceID(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	_, err := mapGroups(t, fx, pid, mapFrom{source: claimSource, sourceID: otherSourceID}, "eng-team")
	wantErr(t, "MapGroups for another source ID", err, principal.ErrNoGroupMapping)

	// Another source ID with a mapping of its own never gets the value of
	// the first.
	fx.SetMapping(t, claimSource, otherSourceID, "ops-team", "grp-ops")

	got, err := mapGroups(t, fx, pid, mapFrom{source: claimSource, sourceID: otherSourceID}, "eng-team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	wantMapping(t, got, map[string][]string{})
}

func testMapperOtherSource(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	_, err := mapGroups(
		t,
		fx,
		pid,
		mapFrom{source: principal.MembershipSourceSCIM, sourceID: claimSourceID},
		"eng-team",
	)
	wantErr(t, "MapGroups for another source", err, principal.ErrNoGroupMapping)
}

func testMapperOtherHome(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	mapperWorld(t, fx.Store)

	eng := engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	got, err := mapGroups(t, fx, fx.NamespacePrincipal(t), claimFrom(), "eng-team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want no group in the home of a principal of a namespace", got)
	}
}

func testMapperRename(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	renamed := newGroup(eng, "engineering")
	renamed.UpdatedAt = at(5)

	if err := fx.Store.UpdateGroup(t.Context(), renamed, entry(), nil); err != nil {
		t.Fatalf("rename: %v", err)
	}

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	wantMapping(t, got, map[string][]string{"eng-team": {eng}})
}

func testMapperNewGroup(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	// A group that is made later, even with the name of the value, joins no
	// mapping.
	mustCreateGroup(t, fx.Store, newGroup("grp-new", "eng-team"))

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	wantMapping(t, got, map[string][]string{"eng-team": {eng}})
}

func testMapperDeletedGroup(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	if err := fx.Store.DeleteGroup(t.Context(), eng, entry()); err != nil {
		t.Fatalf("delete group: %v", err)
	}

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want no deleted group", got)
	}
}

func testMapperCase(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "Eng-Team", eng)

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team", "ENG-TEAM")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want a value that differs in case to map to nothing", got)
	}

	got, err = mapGroups(t, fx, pid, claimFrom(), "Eng-Team")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	wantMapping(t, got, map[string][]string{"Eng-Team": {eng}})
}

func testMapperFailedRead(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)
	fx.BreakReads(t)

	got, err := mapGroups(t, fx, pid, claimFrom(), "eng-team")
	if err == nil {
		t.Fatalf("MapGroups with a failed read = %v, want an error", got)
	}

	if errors.Is(err, principal.ErrNoGroupMapping) {
		t.Fatalf("MapGroups with a failed read = %v, want an error that is not ErrNoGroupMapping", err)
	}

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want none with an error", got)
	}
}

func testMapperSQLText(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	got, err := mapGroups(t, fx, pid, claimFrom(), "' OR 1=1 --", "x' OR '1'='1")
	if err != nil {
		t.Fatalf("MapGroups: %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("mapping = %v, want text for SQL to map to nothing", got)
	}
}

func testMapperHostileValue(t *testing.T, fx GroupMapperFixture) {
	t.Helper()

	pid, eng := mapperWorld(t, fx.Store), engGroup
	fx.SetMapping(t, claimSource, claimSourceID, "eng-team", eng)

	for name, values := range hostileValues() {
		_, err := fx.Mapper.MapGroups(t.Context(), pid, claimSource, claimSourceID, values)
		wantErr(t, "MapGroups with "+name, err, principal.ErrInvalid)
	}

	_, err := fx.Mapper.MapGroups(t.Context(), pid, principal.MembershipSourceLocal, claimSourceID, []string{"x"})
	wantErr(t, "MapGroups for the source local", err, principal.ErrInvalid)

	_, err = fx.Mapper.MapGroups(t.Context(), pid, claimSource, "", []string{"x"})
	wantErr(t, "MapGroups with no source ID", err, principal.ErrInvalid)
}

// hostileValues returns lists of group values that fail the limits.
func hostileValues() map[string][]string {
	return map[string][]string{
		"1001 values":            slices.Repeat([]string{"v"}, principal.MaxGroupClaimValues+1),
		"a value of 257 bytes":   {strings.Repeat("a", principal.MaxGroupClaimValueBytes+1)},
		"a NUL byte":             {"a\x00b"},
		"a CR LF pair":           {"a\r\nb"},
		"an empty value":         {""},
		"text that is not UTF-8": {"a\xffb"},
	}
}

// GroupClaimsFixture is an implementation of principal.GroupClaimApplier
// over a fresh store and a mapper, with the store so that a case can make
// principals and groups and read the memberships and the audit entries.
type GroupClaimsFixture struct {
	// Applier is the implementation under test.
	Applier principal.GroupClaimApplier
	// Store is the store of the principals and the groups. It also keeps the
	// audit log, so that a case can read the entries.
	Store principal.Store
	// Settings is the store of the settings of the installation, in the
	// database of Store.
	Settings setting.Store
	// Mapping sets the mapping of the mapper that Applier uses.
	Mapping GroupMapperFixture
	// WithMapper returns an applier over the same store that reads the
	// mapping with mapper.
	WithMapper func(mapper principal.GroupMapper) principal.GroupClaimApplier
	// WithProtected returns an applier over the same store that uses the
	// given protected-groups check.
	WithProtected func(fn func(ctx context.Context, ids []string) (map[string]bool, error)) principal.GroupClaimApplier
	// WithCover returns an applier over the same store that uses the given
	// cover check for each add, and treats no group as protected.
	WithCover func(
		cover func(ctx context.Context, caller identity.Principal, groupID string) principal.MemberCheck,
	) principal.GroupClaimApplier
	// MakeTempAdmin makes the principal a temporary administrator.
	MakeTempAdmin func(t *testing.T, principalID string)
	// GrantSiteAdministrator gives the subject the site-administrator role on
	// the installation.
	GrantSiteAdministrator func(t *testing.T, subject access.Subject)
	// BreakMemberWrites makes each later insert of a membership fail.
	BreakMemberWrites func(t *testing.T)
	// BreakAuditAppends makes each later append to the audit log fail.
	BreakAuditAppends func(t *testing.T)
}

// RunGroupClaims runs the conformance suite of a
// principal.GroupClaimApplier. Each case names one rule. A case
// that sends hostile input tests one defense-in-depth layer alone, as if every
// other layer had failed.
func RunGroupClaims(t *testing.T, fixture func(t *testing.T) GroupClaimsFixture) {
	t.Helper()

	cases := []struct {
		name string
		test func(t *testing.T, fx GroupClaimsFixture)
	}{
		{"ClaimsNotPresentChangeNothing", testClaimsNotPresent},
		{"SourceCheckWithMapping", testSourceCheckWithMapping},
		{"SourceCheckWithoutMapping", testSourceCheckWithoutMapping},
		{"NoMappingJoinsNoGroupAndChangesNothing", testNoMappingChangesNothing},
		{"NoMappingWritesOneAuditEntry", testNoMappingAudit},
		{"AnEmptyPresentListEndsEachMembershipOfTheSource", testEmptyListEndsMemberships},
		{"AMappedValueAddsAnActiveMembership", testMappedValueAdds},
		{"AnUnmappedValueIsListedAndJoinsNoGroup", testUnmappedValue},
		{"TheCallNeverMakesAGroup", testNeverMakesAGroup},
		{"TheMembershipRecordsTheSourceAndTheSourceID", testMembershipRecordsSource},
		{"AMembershipThatIsAlreadyActiveIsNotAddedAgain", testNotAddedAgain},
		{"AGroupMissingFromTheClaimsEndsTheMembership", testMissingGroupEnds},
		{"AClaimNeverEndsTheMembershipOfTheLastSiteAdministrator", testLastSiteAdminKept},
		{"AClaimMayEndTheMembershipOfASiteAdministratorWhenAnotherExists", testSiteAdminRemovedWithAnother},
		{"OfTwoRemovalsThatEndTheLastSiteAdministratorTheSecondIsRefused", testSecondOfLastTwoRefused},
		{"ALocalMembershipNeverChanges", testLocalNeverChanges},
		{"AMembershipOfAnotherSourceIDNeverChanges", testOtherSourceIDNeverChanges},
		{"APinnedMembershipNeverChanges", testPinnedNeverChanges},
		// The rules for groups from an identity provider.
		{"AProtectedGroupRefusesTheAdd", testProtectedGroupRefusesAdd},
		{"AProtectedGroupRefusesTheAddForSCIM", testProtectedGroupRefusesAddSCIM},
		{"AProtectedGroupRefusesTheAddForLDAP", testProtectedGroupRefusesAddLDAP},
		{"AProtectedCheckFailureRefusesTheAdd", testProtectedCheckFailureRefusesAdd},
		{"AProtectedCheckErrorWithAnAnswerRefusesTheAdd", testProtectedCheckErrorWithAnswerRefusesAdd},
		{"AProtectedCheckWithNoAnswerRefusesTheAdd", testProtectedCheckMissingAnswerRefusesAdd},
		{"AMissingProtectedCheckRefusesTheAdd", testNoProtectedCheckRefusesAdd},
		{"AProtectedGroupThatTrustsTheIdentityProviderAcceptsTheAdd", testTrustedProtectedAdd},
		{"AProtectedGroupThatTrustsTheIdentityProviderAcceptsTheAddForSCIM", testTrustedProtectedAddSCIM},
		{"AProtectedGroupThatTrustsTheIdentityProviderAcceptsTheAddForLDAP", testTrustedProtectedAddLDAP},
		{"AClosedGroupThatTrustsTheIdentityProviderRefusesTheAdd", testTrustedClosedRefused},
		{"AClosedGroupThatTrustsTheIdentityProviderRefusesTheAddForSCIM", testTrustedClosedRefusedSCIM},
		{"AClosedGroupThatTrustsTheIdentityProviderRefusesTheAddForLDAP", testTrustedClosedRefusedLDAP},
		{"AProtectedGroupWhoseTrustWasClearedRefusesTheAdd", testClearedTrustRefuses},
		{"TheTrustOfOneGroupDoesNotOpenAnother", testTrustOfAnotherGroupRefuses},
		{"TheCoverRuleHoldsForATrustedGroup", testTrustedCoverRefuses},
		{"ARemovalFromATrustedProtectedGroupSuspendsTheMembership", testTrustedRemovalSuspends},
		{"AnAddNeverFollowsAClearOfTheTrust", testTrustRace},
		{"AnAddNeverFollowsACloseOfATrustedGroup", testCloseRace},
		{"ACoverCheckThatRefusesKeepsTheMemberOut", testCoverRefusalKeepsMemberOut},
		{"TheCoverCheckRunsAsTheMemberInTheWriteTransaction", testCoverRunsAsMemberInTx},
		{"AGroupClosedToTheIdentityProviderRefusesTheAdd", testClosedGroupRefusesAdd},
		{"AGroupClosedToTheIdentityProviderRefusesTheAddForSCIM", testClosedGroupRefusesAddSCIM},
		{"AGroupClosedToTheIdentityProviderRefusesTheAddForLDAP", testClosedGroupRefusesAddLDAP},
		{"ARefusedClosedAddWritesAuditAndKeepsLocalSource", testRefusedClosedAddKeepsLocalSource},
		{"ARefusedProtectedAddWritesAuditAndKeepsLocalSource", testRefusedProtectedAddKeepsLocalSource},
		{"ARefusedAddAuditFailureKeepsLocalSource", testRefusedAddAuditFailureKeepsLocalSource},
		{"FullSyncAcceptsTheAddToAProtectedGroup", testFullSyncAdd},
		{"AClosedGroupRefusesTheAddWithFullSync", testFullSyncClosedRefused},
		{"TheCoverRuleHoldsWithFullSync", testFullSyncCoverRefuses},
		{"AProtectedGroupRefusesTheAddAfterFullSyncIsOff", testFullSyncOffRefuses},
		{"AnAddNeverFollowsTheEndOfFullSync", testFullSyncRace},
		{"ARemovalFromAProtectedGroupSuspendsTheMembership", testProtectedRemovalSuspends},
		{"ARemovalFromAProtectedGroupWithFullSyncIsFinal", testFullSyncRemovalFinal},
		{"ASuspendedMembershipThatTheClaimsNameAgainStaysSuspended", testSuspendedStaysSuspended},
		{"ARemovalFromAGroupWhoseCheckFailsSuspendsTheMembership", testFailedCheckRemovalSuspends},
		{"RemovalsCountForTheMassSuspensionAlert", testSuspensionsCount},
		{"AClaimNeverSuspendsTheMembershipOfTheLastSiteAdministrator", testLastSiteAdminNotSuspended},
		// Audit entries.
		{"EachAddRemovalSuspensionAndRefusalWritesAnAuditEntry", testEachEffectAudited},
		{"TheAuditEntriesAreInTheTransactionOfTheChanges", testAuditEntriesCarryTheCall},
		{"UnmappedValuesWriteOneAuditEntryWithTheBoundedList", testUnmappedAudit},
		// Layer 1: the boundary.
		{"MoreThanTheLimitOfGroupsIsErrInvalid", testTooManyGroups},
		{"AGroupValueLongerThanTheLimitIsErrInvalid", testLongValue},
		{"AGroupValueWithControlCharactersIsErrInvalid", testControlCharacters},
		{"TheSourceLocalIsErrInvalid", testSourceLocal},
		{"AnEmptySourceIDIsErrInvalid", testEmptySourceID},
		// Layer 2: the value as text for SQL.
		{"AValueThatIsSQLTextJoinsNoGroup", testSQLText},
		// Layer 4: the principal of the claims.
		{"AnUnknownPrincipalIsErrNotFound", testUnknownPrincipal},
		{"ADisabledPrincipalIsErrDisabled", testDisabledPrincipal},
		{"AServicePrincipalIsErrNotSignInTarget", testServicePrincipal},
		{"ABreakGlassAccountIsErrNotSignInTarget", testBreakGlassAccount},
		{"ATemporaryAdministratorIsErrNotSignInTarget", testTempAdmin},
		{"AGroupIDOfAnotherHomeFromTheMapperIsRefused", testGroupOfAnotherHome},
		// Layer 5: fail closed.
		{"AFailedMapperReadChangesNothingAndReturnsTheError", testFailedMapper},
		{"AFailedWriteChangesNothingAndReturnsTheError", testFailedWrite},
		{"AFailedAuditWriteChangesNothing", testFailedAudit},
		{"AFailedAuditWriteChangesNoTrust", testFailedAuditTrust},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t, fixture(t))
		})
	}
}

// claimsWorld makes a person, the groups "eng" and "ops", and the mapping
// "eng-team" to eng and "ops-team" to ops for the source claim and the
// source ID oidc-1.
func claimsWorld(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	mustCreatePrincipal(t, fx.Store, newPrincipal(claimPerson, "alice", principal.KindPerson))
	mustCreateGroup(t, fx.Store, newGroup("grp-eng", "eng"))
	mustCreateGroup(t, fx.Store, newGroup("grp-ops", "ops"))
	fx.Mapping.SetMapping(t, claimSource, claimSourceID, "eng-team", "grp-eng")
	fx.Mapping.SetMapping(t, claimSource, claimSourceID, "ops-team", "grp-ops")
}

// claims returns present claims of the person for the source ID oidc-1.
func claims(groups ...string) principal.GroupClaims {
	return principal.GroupClaims{
		SourceCheck: nil,
		PrincipalID: claimPerson, Source: claimSource, SourceID: claimSourceID, Groups: groups, Present: true,
	}
}

func apply(t *testing.T, fx GroupClaimsFixture, c principal.GroupClaims) principal.GroupClaimResult {
	t.Helper()

	res, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), c)
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	return res
}

// currentGroups returns the sorted IDs of the current groups of the person.
func currentGroups(t *testing.T, s principal.Store) []string {
	t.Helper()

	groups, _, err := s.ListGroupsOf(t.Context(), claimPerson, all())
	if err != nil {
		t.Fatalf("list groups of the person: %v", err)
	}

	ids := make([]string, 0, len(groups))
	for i := range groups {
		ids = append(ids, groups[i].ID)
	}

	slices.Sort(ids)

	return ids
}

// memberOf returns the current membership of the person in the group.
func memberOf(t *testing.T, s principal.Store, groupID string) (principal.Member, bool) {
	t.Helper()

	members, _, err := s.ListMembers(t.Context(), groupID, all())
	if err != nil {
		t.Fatalf("list members of %s: %v", groupID, err)
	}

	for i := range members {
		if members[i].PrincipalID == claimPerson {
			return members[i], true
		}
	}

	var none principal.Member

	return none, false
}

// auditEntries returns each entry of the scope @server.
func auditEntries(t *testing.T, s principal.Store) []audit.Entry {
	t.Helper()

	l, ok := s.(auditLister)
	if !ok {
		t.Fatalf("the store %T keeps no audit log to read", s)
	}

	listing, err := l.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	// The log lists the newest entry first. The cases read it oldest first.
	entries := slices.Clone(listing.Entries)
	slices.SortFunc(entries, func(a, b audit.Entry) int { return int(a.Sequence - b.Sequence) })

	return entries
}

// entriesAfter returns the entries that follow the first n entries, oldest
// first.
func entriesAfter(t *testing.T, s principal.Store, n int) []audit.Entry {
	t.Helper()

	got := auditEntries(t, s)
	if len(got) < n {
		t.Fatalf("audit entries = %d, want at least %d", len(got), n)
	}

	return got[n:]
}

func actionsOf(entries []audit.Entry) []string {
	out := make([]string, 0, len(entries))
	for i := range entries {
		out = append(out, entries[i].Action)
	}

	slices.Sort(out)

	return out
}

// requireUnchanged fails unless the person is in exactly want groups and the
// audit log has n entries.
func requireUnchanged(t *testing.T, s principal.Store, wantGroups []string, n int) {
	t.Helper()

	equalStrings(t, "groups of the person", currentGroups(t, s), wantGroups)

	if got := len(auditEntries(t, s)); got != n {
		t.Fatalf("audit entries = %d, want %d: the call must write none", got, n)
	}
}

func testClaimsNotPresent(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	before := len(auditEntries(t, fx.Store))
	c := claims("eng-team")
	c.Present = false

	res := apply(t, fx, c)
	if len(res.Added)+len(res.Removed)+len(res.Unmapped) != 0 || res.NoMapping {
		t.Fatalf("result = %+v, want an empty result", res)
	}

	requireUnchanged(t, fx.Store, []string{}, before)
}

func testNoMappingChangesNothing(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	mustCreatePrincipal(t, fx.Store, newPrincipal(claimPerson, "alice", principal.KindPerson))
	mustCreateGroup(t, fx.Store, newGroup("grp-eng", "eng"))
	mustAddMember(t, fx.Store, "grp-eng", claimPerson)

	res := apply(t, fx, claims("eng-team"))
	if !res.NoMapping || len(res.Added) != 0 || len(res.Removed) != 0 {
		t.Fatalf("result = %+v, want NoMapping and no change", res)
	}

	if !slices.Equal(res.Unmapped, []string{"eng-team"}) {
		t.Fatalf("unmapped = %v, want every value", res.Unmapped)
	}

	// The local membership stays.
	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{"grp-eng"})
}

func testNoMappingAudit(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	mustCreatePrincipal(t, fx.Store, newPrincipal(claimPerson, "alice", principal.KindPerson))

	before := len(auditEntries(t, fx.Store))
	apply(t, fx, claims("eng-team"))

	got := entriesAfter(t, fx.Store, before)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimNoMapping || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied entry %q", got, principal.AuditActionClaimNoMapping)
	}
}

func testEmptyListEndsMemberships(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team", "ops-team"))
	equalStrings(t, "groups after the add", currentGroups(t, fx.Store), []string{"grp-eng", "grp-ops"})

	res := apply(t, fx, claims())
	if !slices.Equal(sortedCopy(res.Removed), []string{"grp-eng", "grp-ops"}) {
		t.Fatalf("removed = %v, want both groups", res.Removed)
	}

	equalStrings(t, "groups after the empty list", currentGroups(t, fx.Store), []string{})
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)

	return out
}

func testMappedValueAdds(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	res := apply(t, fx, claims("eng-team"))
	if !slices.Equal(res.Added, []string{"grp-eng"}) {
		t.Fatalf("added = %v, want grp-eng", res.Added)
	}

	m, ok := memberOf(t, fx.Store, "grp-eng")
	if !ok || m.State != principal.MembershipStateActive {
		t.Fatalf("membership = %+v (found %v), want an active membership", m, ok)
	}
}

func testUnmappedValue(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	res := apply(t, fx, claims("eng-team", "marketing"))
	if !slices.Equal(res.Unmapped, []string{"marketing"}) {
		t.Fatalf("unmapped = %v, want the value that maps to no group", res.Unmapped)
	}

	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{"grp-eng"})
}

func testNeverMakesAGroup(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	_, before, err := fx.Store.ListGroups(t.Context(), all())
	if err != nil {
		t.Fatalf("list groups: %v", err)
	}

	apply(t, fx, claims("eng-team", "marketing", "sales"))

	_, after, err := fx.Store.ListGroups(t.Context(), all())
	if err != nil {
		t.Fatalf("list groups: %v", err)
	}

	if before != after {
		t.Fatalf("groups = %d, want %d: the call must not make a group", after, before)
	}
}

func testMembershipRecordsSource(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team"))

	m, ok := memberOf(t, fx.Store, "grp-eng")
	if !ok {
		t.Fatal("no membership in grp-eng")
	}

	if m.Source != claimSource || m.SourceID != claimSourceID || m.Pinned || !m.AddedAt.Equal(entry().At) {
		t.Fatalf("membership = %+v, want source %q, source ID %q, not pinned, added at the time of the entry",
			m, claimSource, claimSourceID)
	}
}

func testNotAddedAgain(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team"))

	before := len(auditEntries(t, fx.Store))
	first, _ := memberOf(t, fx.Store, "grp-eng")

	res := apply(t, fx, claims("eng-team"))
	if len(res.Added) != 0 || len(res.Removed) != 0 {
		t.Fatalf("result = %+v, want no change", res)
	}

	again, _ := memberOf(t, fx.Store, "grp-eng")
	if !again.AddedAt.Equal(first.AddedAt) {
		t.Fatalf("added at = %v, want %v: the membership must stay", again.AddedAt, first.AddedAt)
	}

	requireUnchanged(t, fx.Store, []string{"grp-eng"}, before)
}

func testMissingGroupEnds(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team", "ops-team"))

	res := apply(t, fx, claims("eng-team"))
	if !slices.Equal(res.Removed, []string{"grp-ops"}) {
		t.Fatalf("removed = %v, want grp-ops", res.Removed)
	}

	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{"grp-eng"})
}

// groupSubject names the group as a subject of a grant.
func groupSubject(id string) access.Subject {
	return access.Subject{Kind: access.SubjectGroup, ID: id}
}

func testLastSiteAdminKept(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	fx.GrantSiteAdministrator(t, groupSubject(engGroup))
	apply(t, fx, claims("eng-team"))

	n := len(auditEntries(t, fx.Store))
	res := apply(t, fx, claims())

	if len(res.Removed) != 0 || !slices.Equal(res.Refused, []string{engGroup}) {
		t.Fatalf("result = %+v, want the removal refused and the group kept", res)
	}

	if _, ok := memberOf(t, fx.Store, engGroup); !ok {
		t.Fatal("the membership of the last site administrator ended")
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRefuse || got[0].Outcome != audit.OutcomeDenied ||
		got[0].Object != "group:"+engGroup {
		t.Fatalf("entries = %+v, want one denied refusal for %s", got, engGroup)
	}
}

func testSiteAdminRemovedWithAnother(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	mustCreatePrincipal(t, fx.Store, newPrincipal("prn-second", "bob", principal.KindPerson))
	fx.GrantSiteAdministrator(t, groupSubject(engGroup))
	fx.GrantSiteAdministrator(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-second"})
	apply(t, fx, claims("eng-team"))

	res := apply(t, fx, claims())
	if !slices.Equal(res.Removed, []string{engGroup}) || len(res.Refused) != 0 {
		t.Fatalf("result = %+v, want the removal allowed while another site administrator exists", res)
	}
}

func testSecondOfLastTwoRefused(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	fx.GrantSiteAdministrator(t, groupSubject(engGroup))
	fx.GrantSiteAdministrator(t, groupSubject(opsGroup))
	apply(t, fx, claims("eng-team", "ops-team"))

	res := apply(t, fx, claims())
	if !slices.Equal(res.Removed, []string{engGroup}) || !slices.Equal(res.Refused, []string{opsGroup}) {
		t.Fatalf("result = %+v, want the first removal allowed and the second refused", res)
	}

	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{opsGroup})
}

func testLocalNeverChanges(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	mustAddMember(t, fx.Store, "grp-ops", claimPerson)
	mustAddMember(t, fx.Store, "grp-eng", claimPerson)

	// The claims name eng, where the person is a local member, and not ops.
	res := apply(t, fx, claims("eng-team"))
	if len(res.Added) != 0 || len(res.Removed) != 0 {
		t.Fatalf("result = %+v, want no change to a local membership", res)
	}

	for _, gid := range []string{"grp-eng", "grp-ops"} {
		m, ok := memberOf(t, fx.Store, gid)
		if !ok || m.Source != principal.MembershipSourceLocal {
			t.Fatalf("membership in %s = %+v (found %v), want the local membership", gid, m, ok)
		}
	}
}

func testOtherSourceIDNeverChanges(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	addClaimMember(t, fx.Store, "grp-ops", otherSourceID, false)

	res := apply(t, fx, claims("eng-team"))
	if len(res.Removed) != 0 {
		t.Fatalf("removed = %v, want none: another source ID keeps its membership", res.Removed)
	}

	m, ok := memberOf(t, fx.Store, "grp-ops")
	if !ok || m.SourceID != otherSourceID {
		t.Fatalf("membership = %+v (found %v), want the one of source ID %q", m, ok, otherSourceID)
	}
}

func testPinnedNeverChanges(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	addClaimMember(t, fx.Store, "grp-ops", claimSourceID, true)

	res := apply(t, fx, claims("eng-team"))
	if len(res.Removed) != 0 {
		t.Fatalf("removed = %v, want none: a pinned membership stays", res.Removed)
	}

	m, ok := memberOf(t, fx.Store, "grp-ops")
	if !ok || !m.Pinned {
		t.Fatalf("membership = %+v (found %v), want the pinned membership", m, ok)
	}
}

// addClaimMember makes a membership of the person from a claim.
func addClaimMember(t *testing.T, s principal.Store, groupID, sourceID string, pinned bool) {
	t.Helper()

	m := principal.Membership{
		AddedAt: at(1), SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: claimPerson,
		Source: claimSource, SourceID: sourceID, State: principal.MembershipStateActive, Pinned: pinned,
	}
	allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })
	if err := s.AddMember(t.Context(), m, entry(), allowCheck, nil); err != nil {
		t.Fatalf("add the claim membership: %v", err)
	}
}

// fakeMapper is a principal.GroupMapper with a fixed answer.
type fakeMapper struct {
	out map[string][]string
	err error
}

func (f fakeMapper) MapGroups(
	_ context.Context, _ string, _ principal.MembershipSource, _ string, _ []string,
) (map[string][]string, error) {
	return f.out, f.err
}

func testEachEffectAudited(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	n := len(auditEntries(t, fx.Store))
	apply(t, fx, claims("eng-team"))

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimAdd || got[0].Object != "group:grp-eng" ||
		got[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entries after the add = %+v, want one add entry for grp-eng", got)
	}

	n = len(auditEntries(t, fx.Store))
	apply(t, fx, claims())

	got = entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRemove || got[0].Object != "group:grp-eng" {
		t.Fatalf("entries after the removal = %+v, want one removal entry for grp-eng", got)
	}

	n = len(auditEntries(t, fx.Store))
	refusing := fx.WithMapper(fakeMapper{out: map[string][]string{"eng-team": {"grp-gone"}}, err: nil})

	if _, err := refusing.ApplyGroupClaims(t.Context(), entry(), claims("eng-team")); err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	got = entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRefuse || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries after the refusal = %+v, want one denied refusal entry", got)
	}
}

func testAuditEntriesCarryTheCall(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	n := len(auditEntries(t, fx.Store))
	e := entry()
	e.Subject = "alice-sign-in"
	e.RequestID = "req-1"

	if _, err := fx.Applier.ApplyGroupClaims(t.Context(), e, claims("eng-team", "ops-team")); err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	got := entriesAfter(t, fx.Store, n)
	if !slices.Equal(actionsOf(got), []string{principal.AuditActionClaimAdd, principal.AuditActionClaimAdd}) {
		t.Fatalf("actions = %v, want one add entry for each group", actionsOf(got))
	}

	// The entry keeps the time of the call.
	for i := range got {
		if got[i].Subject != e.Subject || !got[i].At.Equal(e.At) || got[i].RequestID != e.RequestID {
			t.Fatalf("entry = %+v, want the subject and the request of the call, and the time of the call", got[i])
		}
	}
}

func testUnmappedAudit(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	values := make([]string, 1, principal.MaxUnmappedAudited+6)
	values[0] = "eng-team"

	for i := range principal.MaxUnmappedAudited + 5 {
		values = append(values, "other-"+strconv.Itoa(i))
	}

	n := len(auditEntries(t, fx.Store))
	res := apply(t, fx, claims(values...))

	if len(res.Unmapped) != principal.MaxUnmappedAudited+5 {
		t.Fatalf("unmapped = %d values, want %d", len(res.Unmapped), principal.MaxUnmappedAudited+5)
	}

	var unmapped []audit.Entry

	after := entriesAfter(t, fx.Store, n)
	for i := range after {
		if after[i].Action == principal.AuditActionClaimUnmapped {
			unmapped = append(unmapped, after[i])
		}
	}

	if len(unmapped) != 1 {
		t.Fatalf("unmapped entries = %d, want one", len(unmapped))
	}

	listed := 0

	for _, c := range unmapped[0].Changes {
		if strings.HasPrefix(c.Key, "unmapped.") {
			listed++
		}

		if c.Key == "unmappedCount" && c.New != strconv.Itoa(principal.MaxUnmappedAudited+5) {
			t.Fatalf("unmappedCount = %s, want %d", c.New, principal.MaxUnmappedAudited+5)
		}
	}

	if listed != principal.MaxUnmappedAudited {
		t.Fatalf("listed values = %d, want the bound %d", listed, principal.MaxUnmappedAudited)
	}
}

// requireInvalid applies c and fails unless the call returns ErrInvalid and
// changes nothing.
func requireInvalid(t *testing.T, fx GroupClaimsFixture, what string, c principal.GroupClaims) {
	t.Helper()

	before := len(auditEntries(t, fx.Store))

	_, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), c)
	wantErr(t, what, err, principal.ErrInvalid)
	requireUnchanged(t, fx.Store, []string{}, before)
}

func testTooManyGroups(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	requireInvalid(t, fx, "1001 values", claims(hostileValues()["1001 values"]...))
}

func testLongValue(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	requireInvalid(t, fx, "a value of 257 bytes", claims(hostileValues()["a value of 257 bytes"]...))

	// The limit itself is valid.
	apply(t, fx, claims(strings.Repeat("a", principal.MaxGroupClaimValueBytes)))
}

func testControlCharacters(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	for _, name := range []string{"a NUL byte", "a CR LF pair", "an empty value", "text that is not UTF-8"} {
		requireInvalid(t, fx, name, claims(hostileValues()[name]...))
	}
}

func testSourceLocal(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	c := claims("eng-team")
	c.Source = principal.MembershipSourceLocal

	requireInvalid(t, fx, "the source local", c)
}

func testEmptySourceID(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	c := claims("eng-team")
	c.SourceID = ""

	requireInvalid(t, fx, "an empty source ID", c)
}

func testSQLText(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	res := apply(t, fx, claims("' OR 1=1 --", "x' OR '1'='1"))
	if len(res.Added) != 0 || len(res.Unmapped) != 2 {
		t.Fatalf("result = %+v, want no group and two unmapped values", res)
	}

	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{})
}

func testUnknownPrincipal(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	c := claims("eng-team")
	c.PrincipalID = "prn-nobody"

	_, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), c)
	wantErr(t, "an unknown principal", err, principal.ErrNotFound)
}

func testDisabledPrincipal(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	if err := fx.Store.DisablePrincipal(t.Context(), claimPerson, entry()); err != nil {
		t.Fatalf("disable: %v", err)
	}

	before := len(auditEntries(t, fx.Store))

	_, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	wantErr(t, "a disabled principal", err, principal.ErrDisabled)
	requireUnchanged(t, fx.Store, []string{}, before)
}

func testServicePrincipal(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	mustCreatePrincipal(t, fx.Store, newPrincipal("prn-service", "ci-bot", principal.KindService))

	c := claims("eng-team")
	c.PrincipalID = "prn-service"

	before := len(auditEntries(t, fx.Store))

	_, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), c)
	wantErr(t, "a service principal", err, principal.ErrNotSignInTarget)
	requireUnchanged(t, fx.Store, []string{}, before)
}

func testBreakGlassAccount(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	p := newPrincipal("prn-glass", "glass", principal.KindPerson)
	p.BreakGlass = true

	mustCreatePrincipal(t, fx.Store, p)

	c := claims("eng-team")
	c.PrincipalID = "prn-glass"

	before := len(auditEntries(t, fx.Store))

	_, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), c)
	wantErr(t, "a break-glass account", err, principal.ErrNotSignInTarget)
	requireUnchanged(t, fx.Store, []string{}, before)
}

func testTempAdmin(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	fx.MakeTempAdmin(t, claimPerson)

	before := len(auditEntries(t, fx.Store))

	_, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	wantErr(t, "a temporary administrator", err, principal.ErrNotSignInTarget)
	requireUnchanged(t, fx.Store, []string{}, before)
}

func testGroupOfAnotherHome(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	directory := newGroup("grp-dir", "directory")
	directory.Source = principal.SourceSCIM

	mustCreateGroup(t, fx.Store, directory)
	mustCreateGroup(t, fx.Store, newGroup("grp-deleted", "deleted"))

	if err := fx.Store.DeleteGroup(t.Context(), "grp-deleted", entry()); err != nil {
		t.Fatalf("delete group: %v", err)
	}

	// The fake mapper returns groups that the real mapper never returns.
	hostile := fx.WithMapper(fakeMapper{
		out: map[string][]string{"eng-team": {"grp-elsewhere", "grp-deleted", "grp-dir"}}, err: nil,
	})

	n := len(auditEntries(t, fx.Store))

	res, err := hostile.ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if len(res.Added) != 0 || len(res.Refused) != 3 {
		t.Fatalf("result = %+v, want no add and three refused groups", res)
	}

	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{})

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 3 {
		t.Fatalf("entries = %+v, want one refusal entry for each group", got)
	}

	for i := range got {
		if got[i].Action != principal.AuditActionClaimRefuse || got[i].Outcome != audit.OutcomeDenied {
			t.Fatalf("entry = %+v, want a denied refusal", got[i])
		}
	}
}

func testFailedMapper(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	errMapper := namespace.ErrUnavailable
	failing := fx.WithMapper(fakeMapper{out: nil, err: errMapper})
	before := len(auditEntries(t, fx.Store))

	_, err := failing.ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	wantErr(t, "a failed mapper", err, errMapper)
	requireUnchanged(t, fx.Store, []string{}, before)
}

func testFailedWrite(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	before := len(auditEntries(t, fx.Store))

	fx.BreakMemberWrites(t)

	if _, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), claims("eng-team", "ops-team")); err == nil {
		t.Fatal("ApplyGroupClaims with a failed write returned no error")
	}

	requireUnchanged(t, fx.Store, []string{}, before)
}

func testFailedAudit(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)

	before := len(auditEntries(t, fx.Store))

	fx.BreakAuditAppends(t)

	if _, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), claims("eng-team", "ops-team")); err == nil {
		t.Fatal("ApplyGroupClaims with a failed audit write returned no error")
	}

	equalStrings(t, "groups of the person", currentGroups(t, fx.Store), []string{})

	// The log refuses appends now, so a read of the count is all that remains.
	if got := len(auditEntries(t, fx.Store)); got != before {
		t.Fatalf("audit entries = %d, want %d", got, before)
	}
}

// errProtectCheck is the error of a failed protected-groups check.
var errProtectCheck = errors.New("boom")

func claimsFor(source principal.MembershipSource, groups ...string) principal.GroupClaims {
	return principal.GroupClaims{
		SourceCheck: nil,
		PrincipalID: claimPerson,
		Source:      source,
		SourceID:    claimSourceID,
		Groups:      groups,
		Present:     true,
	}
}

func requireRefusedAdd(t *testing.T, fx GroupClaimsFixture, source principal.MembershipSource, reason string) {
	t.Helper()
	claimsWorld(t, fx)
	if source != claimSource {
		fx.Mapping.SetMapping(t, source, claimSourceID, "eng-team", "grp-eng")
	}
	n := len(auditEntries(t, fx.Store))
	res, err := fx.WithProtected(func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{"grp-eng": true}, nil
	}).ApplyGroupClaims(t.Context(), entry(), claimsFor(source, "eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}
	if !slices.Equal(res.Refused, []string{"grp-eng"}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want refused grp-eng only", res)
	}
	if _, ok := memberOf(t, fx.Store, "grp-eng"); ok {
		t.Fatal("membership in grp-eng was added")
	}
	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRefuse || got[0].Outcome != audit.OutcomeDenied ||
		got[0].Object != "group:grp-eng" {
		t.Fatalf("entries = %+v, want one denied refusal for grp-eng", got)
	}
	if !hasReason(got[0].Changes, reason) {
		t.Fatalf("refusal changes = %+v, want reason %q", got[0].Changes, reason)
	}
}

// hasReason reports whether the changes hold the reason.
func hasReason(changes []audit.Change, reason string) bool {
	for _, c := range changes {
		if c.Key == "reason" && c.New == reason {
			return true
		}
	}

	return false
}

func testProtectedGroupRefusesAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireRefusedAdd(t, fx, claimSource, "the group is protected")
}

func testProtectedGroupRefusesAddSCIM(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireRefusedAdd(t, fx, principal.MembershipSourceSCIM, "the group is protected")
}

func testProtectedGroupRefusesAddLDAP(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireRefusedAdd(t, fx, principal.MembershipSourceLDAP, "the group is protected")
}

// requireCheckFailedRefusal proves that an add is refused with the
// check-failed reason when the protected check gives the answer of fn.
func requireCheckFailedRefusal(
	t *testing.T, fx GroupClaimsFixture, fn func(context.Context, []string) (map[string]bool, error),
) {
	t.Helper()
	claimsWorld(t, fx)
	n := len(auditEntries(t, fx.Store))
	res, err := fx.WithProtected(fn).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}
	if !slices.Equal(res.Refused, []string{"grp-eng"}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want refused grp-eng", res)
	}
	if _, ok := memberOf(t, fx.Store, "grp-eng"); ok {
		t.Fatal("membership in grp-eng was added")
	}
	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied refusal", got)
	}
	if !hasReason(got[0].Changes, "the group is protected (the protection check failed)") {
		t.Fatalf("changes = %+v, want fail-closed reason", got[0].Changes)
	}
}

func testProtectedCheckFailureRefusesAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireCheckFailedRefusal(t, fx, func(context.Context, []string) (map[string]bool, error) {
		return nil, errProtectCheck
	})
}

// testProtectedCheckErrorWithAnswerRefusesAdd covers a check that gives a
// "not protected" answer and an error: the error wins.
func testProtectedCheckErrorWithAnswerRefusesAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireCheckFailedRefusal(t, fx, func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{"grp-eng": false}, errProtectCheck
	})
}

// testProtectedCheckMissingAnswerRefusesAdd covers a check that gives no
// answer for the group: an unknown group is protected.
func testProtectedCheckMissingAnswerRefusesAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireCheckFailedRefusal(t, fx, func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{}, nil
	})
}

// testNoProtectedCheckRefusesAdd covers an applier that has no protected
// check: it refuses the add.
func testNoProtectedCheckRefusesAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireCheckFailedRefusal(t, fx, nil)
}

// closeGroup closes the group engGroup to the identity provider.
func closeGroup(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	g, err := fx.Store.GetGroup(t.Context(), engGroup)
	if err != nil {
		t.Fatalf("get group: %v", err)
	}
	g.ClosedToIdentityProvider = true
	g.UpdatedAt = at(5)
	if err := fx.Store.UpdateGroup(t.Context(), g, entry(), nil); err != nil {
		t.Fatalf("update group: %v", err)
	}
}

func requireClosedRefused(t *testing.T, fx GroupClaimsFixture, source principal.MembershipSource) {
	t.Helper()
	claimsWorld(t, fx)
	closeGroup(t, fx)
	if source != claimSource {
		fx.Mapping.SetMapping(t, source, claimSourceID, "eng-team", "grp-eng")
	}
	n := len(auditEntries(t, fx.Store))
	res, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), claimsFor(source, "eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}
	if !slices.Equal(res.Refused, []string{"grp-eng"}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want refused grp-eng", res)
	}
	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRefuse || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want denied refusal", got)
	}
	found := false
	for _, c := range got[0].Changes {
		if c.Key == "reason" && c.New == "the group is closed to the identity provider" {
			found = true
		}
	}
	if !found {
		t.Fatalf("changes = %+v, want closed reason", got[0].Changes)
	}
}

func testClosedGroupRefusesAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireClosedRefused(t, fx, claimSource)
}

func testClosedGroupRefusesAddSCIM(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireClosedRefused(t, fx, principal.MembershipSourceSCIM)
}

func testClosedGroupRefusesAddLDAP(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireClosedRefused(t, fx, principal.MembershipSourceLDAP)
}

func testRefusedClosedAddKeepsLocalSource(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	claimsWorld(t, fx)
	mustAddMember(t, fx.Store, "grp-eng", claimPerson)
	closeGroup(t, fx)
	res, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}
	if len(res.Added) != 0 {
		t.Fatalf("result = %+v, want no add", res)
	}
	m, ok := memberOf(t, fx.Store, "grp-eng")
	if !ok || m.Source != principal.MembershipSourceLocal {
		t.Fatalf("membership = %+v (found %v), want local membership kept", m, ok)
	}
}

func testRefusedProtectedAddKeepsLocalSource(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	claimsWorld(t, fx)
	mustAddMember(t, fx.Store, "grp-eng", claimPerson)
	res, err := fx.WithProtected(func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{"grp-eng": true}, nil
	}).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}
	if !slices.Equal(res.Refused, []string{"grp-eng"}) {
		t.Fatalf("result = %+v, want refused", res)
	}
	m, ok := memberOf(t, fx.Store, "grp-eng")
	if !ok || m.Source != principal.MembershipSourceLocal {
		t.Fatalf("membership = %+v (found %v), want local membership kept", m, ok)
	}
}

func testRefusedAddAuditFailureKeepsLocalSource(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	claimsWorld(t, fx)
	mustAddMember(t, fx.Store, "grp-eng", claimPerson)
	fx.BreakAuditAppends(t)
	_, err := fx.WithProtected(func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{"grp-eng": true}, nil
	}).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err == nil {
		t.Fatal("expected error")
	}
	m, ok := memberOf(t, fx.Store, "grp-eng")
	if !ok || m.Source != principal.MembershipSourceLocal {
		t.Fatalf("membership = %+v (found %v), want local membership kept on audit failure", m, ok)
	}
}

// errCoverRefused is the refusal of the hostile cover check.
var errCoverRefused = errors.New("hostile cover check refuses")

// testCoverRefusalKeepsMemberOut proves the cover rule of the store alone:
// a cover check that refuses keeps the person out of the group, and the
// refusal is in the audit log with the outcome denied.
func testCoverRefusalKeepsMemberOut(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	claimsWorld(t, fx)
	n := len(auditEntries(t, fx.Store))

	refuse := func(context.Context, identity.Principal, string) principal.MemberCheck {
		return func(context.Context, principal.GroupReads) error { return errCoverRefused }
	}

	res, err := fx.WithCover(refuse).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{"grp-eng"}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want refused grp-eng", res)
	}

	if _, ok := memberOf(t, fx.Store, "grp-eng"); ok {
		t.Fatal("a cover check that refuses added the membership in grp-eng")
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied refusal", got)
	}

	if !hasReason(got[0].Changes, "the member does not cover the reach of the group") {
		t.Fatalf("changes = %+v, want the cover reason", got[0].Changes)
	}
}

// errNoSubjectReads is the failure of a cover check whose reads read no
// subjects.
var errNoSubjectReads = errors.New("the reads of the check read no subjects")

// coverCall is what one run of the recording cover check saw.
type coverCall struct {
	group  string
	caller identity.Principal
	groups []string
	err    error
}

// recordingCover returns a cover check that records, for each run, the
// caller and the groups of the caller that the reads of the check see.
func recordingCover(calls *[]coverCall) func(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(_ context.Context, caller identity.Principal, groupID string) principal.MemberCheck {
		return func(ctx context.Context, r principal.GroupReads) error {
			c := coverCall{group: groupID, caller: caller, groups: nil, err: nil}
			c.groups, c.err = groupsSeen(ctx, r, caller.Subject)
			*calls = append(*calls, c)

			return c.err
		}
	}
}

// groupsSeen returns the groups of the subject that the reads r see.
func groupsSeen(ctx context.Context, r principal.GroupReads, subject string) ([]string, error) {
	reads, ok := r.(access.Callers)
	if !ok {
		return nil, errNoSubjectReads
	}

	subjects, err := reads.SubjectsOf(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("read the subjects of %s: %w", subject, err)
	}

	var groups []string

	for _, sub := range subjects {
		if sub.Kind == access.SubjectGroup {
			groups = append(groups, sub.ID)
		}
	}

	return groups, nil
}

// testCoverRunsAsMemberInTx proves that the store runs the cover check as
// the person of the claims, with reads of the write transaction: the check
// of the second add sees the first add of the same call, which no other
// connection can see before the commit.
func testCoverRunsAsMemberInTx(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	claimsWorld(t, fx)

	var calls []coverCall

	res, err := fx.WithCover(recordingCover(&calls)).
		ApplyGroupClaims(t.Context(), entry(), claims("eng-team", "ops-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if len(res.Added) != 2 || len(calls) != 2 {
		t.Fatalf("result = %+v, calls = %+v, want two adds and two checks", res, calls)
	}

	for i := range calls {
		c := &calls[i]
		if c.err != nil {
			t.Fatalf("the check of %s failed: %v", c.group, c.err)
		}

		if c.caller.Subject != "alice" || c.caller.Admin || c.caller.Kind != identity.KindPerson {
			t.Fatalf("the check of %s ran as %+v, want the person alice with no admin", c.group, c.caller)
		}
	}

	if len(calls[0].groups) != 0 {
		t.Fatalf("the first check saw the groups %v, want none", calls[0].groups)
	}

	if !slices.Equal(calls[1].groups, []string{calls[0].group}) {
		t.Fatalf("the second check saw the groups %v, want %s from the same transaction",
			calls[1].groups, calls[0].group)
	}
}

// protectedOps answers that grp-ops is protected and every other group of
// ids is not.
func protectedOps(_ context.Context, ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = id == opsGroup
	}

	return out, nil
}

// suspendOps adds the person to eng and ops through the claims, then sends
// claims that name eng only to an applier that sees ops as protected, and
// returns the result and the count of the audit entries before that call.
func suspendOps(
	t *testing.T, fx GroupClaimsFixture, check func(context.Context, []string) (map[string]bool, error),
) (principal.GroupClaimResult, int) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team", "ops-team"))

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(check).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	return res, n
}

// requireSuspendedOps fails unless the membership of the person in ops is
// suspended at the time of the call, with one suspend entry that names the
// reason.
func requireSuspendedOps(
	t *testing.T, fx GroupClaimsFixture, res principal.GroupClaimResult, n int, reason string,
) {
	t.Helper()

	if !slices.Equal(res.Suspended, []string{opsGroup}) || len(res.Removed) != 0 {
		t.Fatalf("result = %+v, want grp-ops suspended and nothing removed", res)
	}

	m, ok := memberOf(t, fx.Store, opsGroup)
	if !ok || m.State != principal.MembershipStateSuspended || !m.SuspendedAt.Equal(entry().At) {
		t.Fatalf("membership in grp-ops = %+v (present %t), want suspended at %v", m, ok, entry().At)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimSuspend || got[0].Object != "group:"+opsGroup ||
		got[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entries = %+v, want one suspend entry for grp-ops", got)
	}

	if !hasReason(got[0].Changes, reason) {
		t.Fatalf("suspend entry changes = %+v, want the reason %q", got[0].Changes, reason)
	}
}

func testProtectedRemovalSuspends(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	res, n := suspendOps(t, fx, protectedOps)
	requireSuspendedOps(t, fx, res, n, "the group is protected")

	if eng, ok := memberOf(t, fx.Store, engGroup); !ok || eng.State != principal.MembershipStateActive {
		t.Fatalf("membership in grp-eng = %+v (present %t), want active", eng, ok)
	}
}

// testFailedCheckRemovalSuspends proves that a removal fails closed: when the
// protected check fails, the membership is suspended and not ended.
func testFailedCheckRemovalSuspends(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	res, n := suspendOps(t, fx, func(_ context.Context, ids []string) (map[string]bool, error) {
		out := make(map[string]bool, len(ids))
		for _, id := range ids {
			out[id] = false
		}

		// The answer of grp-eng is false and grp-ops has no answer: the
		// removal of grp-ops fails closed.
		delete(out, opsGroup)

		return out, nil
	})
	requireSuspendedOps(t, fx, res, n, "the group is protected (the protection check failed)")
}

func testSuspendedStaysSuspended(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	suspendOps(t, fx, protectedOps)

	n := len(auditEntries(t, fx.Store))
	res := apply(t, fx, claims("eng-team", "ops-team"))

	if len(res.Added) != 0 || len(res.Removed) != 0 || len(res.Suspended) != 0 {
		t.Fatalf("result = %+v, want no change", res)
	}

	m, ok := memberOf(t, fx.Store, opsGroup)
	if !ok || m.State != principal.MembershipStateSuspended {
		t.Fatalf("membership in grp-ops = %+v (present %t), want suspended", m, ok)
	}

	// Claims that no longer name the group never end the suspended record.
	apply(t, fx, claims("eng-team"))

	if m, ok = memberOf(t, fx.Store, opsGroup); !ok || m.State != principal.MembershipStateSuspended {
		t.Fatalf("membership in grp-ops after a second removal = %+v (present %t), want suspended", m, ok)
	}

	if got := entriesAfter(t, fx.Store, n); len(got) != 0 {
		t.Fatalf("entries = %+v, want none", got)
	}
}

// testSuspensionsCount proves that the result lists each suspension, with the
// removals, so that the caller counts both for the mass removal alert.
func testSuspensionsCount(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	apply(t, fx, claims("eng-team", "ops-team"))

	res, err := fx.WithProtected(protectedOps).ApplyGroupClaims(t.Context(), entry(), claims())
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Removed, []string{engGroup}) || !slices.Equal(res.Suspended, []string{opsGroup}) {
		t.Fatalf("result = %+v, want grp-eng removed and grp-ops suspended", res)
	}
}

// testLastSiteAdminNotSuspended proves that the store refuses a suspension
// that would leave no site administrator: the membership stays active, and
// the call writes one denied refusal.
func testLastSiteAdminNotSuspended(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	fx.GrantSiteAdministrator(t, groupSubject(engGroup))
	apply(t, fx, claims("eng-team"))

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{engGroup: true}, nil
	}).ApplyGroupClaims(t.Context(), entry(), claims())
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if len(res.Suspended) != 0 || !slices.Equal(res.Refused, []string{engGroup}) {
		t.Fatalf("result = %+v, want the suspension refused", res)
	}

	if m, ok := memberOf(t, fx.Store, engGroup); !ok || m.State != principal.MembershipStateActive {
		t.Fatalf("membership of the last site administrator = %+v (present %t), want active", m, ok)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimRefuse || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries = %+v, want one denied refusal", got)
	}
}

func testSourceCheckWithMapping(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	claimsWorld(t, fx)
	checkSourceRefusal(t, fx)
}

func testSourceCheckWithoutMapping(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	mustCreatePrincipal(t, fx.Store, newPrincipal(claimPerson, "alice", principal.KindPerson))
	checkSourceRefusal(t, fx)
}

// checkSourceRefusal proves that the check can refuse the write, including
// the audit entry that the store writes when no mapping exists.
func checkSourceRefusal(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	before := len(auditEntries(t, fx.Store))
	c := claims("eng-team")
	c.SourceCheck = func(context.Context, principal.GroupReads) error { return errCoverRefused }
	if _, err := fx.Applier.ApplyGroupClaims(t.Context(), entry(), c); !errors.Is(err, errCoverRefused) {
		t.Fatalf("ApplyGroupClaims = %v, want the source refusal", err)
	}
	equalStrings(t, "groups after the refusal", currentGroups(t, fx.Store), []string{})
	if got := len(auditEntries(t, fx.Store)); got != before {
		t.Errorf("%d audit entries after refusal, want %d", got, before)
	}
}
