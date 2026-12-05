// Package reviewrequesttest holds the conformance suites of the ports of
// package reviewrequest: Store, GitHost, ClosureResolver and
// ConflictChecker, and the list of the cases of the service of the review
// requests. A new adapter runs the suite of its port with a factory.
//
// Each case states one rule of its port. The first adapter of a port, or the
// service, writes the body of each of its cases before it lands. The
// ConflictChecker suite has bodies; the other suites skip with the reason
// pending.
package reviewrequesttest

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// pending is the reason of each case that has no body yet.
const pending = "pending: the case gets its body with the first adapter of the port"

// The addresses of the conflict cases.
const (
	testAddressApp  = "aws_instance.app"
	testAddressLogs = "aws_s3_bucket.logs"
	testAddressWeb  = "aws_instance.web"
)

type suiteCase struct {
	name string
	test func(t *testing.T)
}

func run(t *testing.T, cases []suiteCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t)
		})
	}
}

func skip(t *testing.T) {
	t.Helper()
	t.Skip(pending)
}

func names(cases []suiteCase) []string {
	out := make([]string, 0, len(cases))

	for _, tc := range cases {
		out = append(out, tc.name)
	}

	return out
}

func pendingCases(list ...string) []suiteCase {
	out := make([]suiteCase, 0, len(list))

	for _, name := range list {
		out = append(out, suiteCase{name: name, test: skip})
	}

	return out
}

// StoreFactory returns a fresh, empty store for one subtest.
type StoreFactory func(t *testing.T) reviewrequest.Store

// RunStore runs each case of the Store suite.
func RunStore(t *testing.T, _ StoreFactory) {
	t.Helper()
	run(t, storeCases())
}

// StoreCaseNames returns the name of each case of the Store suite, in order.
func StoreCaseNames() []string { return names(storeCases()) }

func storeCases() []suiteCase {
	return pendingCases(
		"PutThenGetReturnsTheRecordAsStored",
		"GetOfAnotherNamespaceIsNotFound",
		"PutWithAStaleVersionIsAConflictAndChangesNothing",
		"PutWithAStaleFenceIsFencedAndChangesNothing",
		"PutWithAFenceOfAnotherNamespaceIsFencedAndChangesNothing",
		"PutAppendsTheAuditEntryInTheSameTransaction",
		"PutWithAnInvalidAuditEntryChangesNothing",
		"ByChangeOrderFindsTheRecordThatCarriesIt",
		"ByChangeOrderOfAnotherNamespaceIsNotFound",
		"PutRefusesAnInvalidReference",
	)
}

// GitHostFactory returns a GitHost over a fake Git host for one subtest.
type GitHostFactory func(t *testing.T) reviewrequest.GitHost

// RunGitHost runs each case of the GitHost suite.
func RunGitHost(t *testing.T, _ GitHostFactory) {
	t.Helper()
	run(t, gitHostCases())
}

// GitHostCaseNames returns the name of each case of the GitHost suite, in
// order.
func GitHostCaseNames() []string { return names(gitHostCases()) }

func gitHostCases() []suiteCase {
	return pendingCases(
		"ReadReturnsTheHeadTheReviewsAndTheRequirements",
		"ReadNamesTheCommitOfEachReviewWhereTheGitHostHasOne",
		"ReadReportsTheCreatorOfEachStatus",
		"ReadLeavesOutOnlyTheStatusesThatTheAppCreatedFromTheRequirements",
		"AStatusOfAnOpenDustpanNameFromAnotherCreatorStaysARequirement",
		"ReadReportsTheMergerTheQueuerAndTheMergeCommit",
		"ReadOfAMergeStateThatIsNotComputedIsUnknown",
		"ReadNeverAsksTheGitHostToComputeTheMergeStateAgain",
		"ReadOfAnUnknownReviewRequestIsNotFound",
		"ReadReturnsAuthorsByImmutableAccountID",
		"ReadDoesNotMakeACoAuthoredByTrailerAnAuthor",
		"ReadNamesThePersonBehindABotPushOrNoPerson",
		"ReadNamesTheAppIDOfABotAndNeverItsLogin",
		"ReadMarksABotPushWithNoKnownPerson",
		"ReadReturnsAccountIDsAndNoPrincipal",
		"RulesReportTheRequiredStatusesAndTheirApp",
		"RulesReportTheBypassList",
		"RulesReportThatTheAppCanBypass",
		"RulesThatTheAppCannotReadAreUnknown",
		"PermissionReportsWriteAccess",
		"PermissionOfAnUnknownAccountIsNone",
		"PostStatusTwiceWithOneNameReplacesIt",
		"PutCommentEditsTheCommentThatItNames",
		"DeleteCommentDeletesTheComment",
		"ReactAddsTheReaction",
		"MergeOfAMovedHeadIsHeadMoved",
		"MergeThatTheGitHostRefusesCarriesItsAnswer",
		"MergeIsRefusedWhenTheAppCanBypass",
		"MergeIsRefusedWhenTheRulesNoLongerRequireTheStatus",
		"MergeReturnsTheMergeCommit",
		"AReferenceThatFailsValidationIsInvalidWithNoCall",
		"ACommitThatFailsValidationIsInvalidWithNoCall",
		"AnAccountIDThatFailsValidationIsInvalidWithNoCall",
		"AnEmojiOutsideTheAllowListIsInvalidWithNoCall",
		"AMergeMethodOutsideTheAllowListIsInvalidWithNoCall",
		"ACommentBodyAboveTheLimitIsInvalidWithNoCall",
		"ATimeoutIsUnavailable",
	)
}

// ClosureFactory returns a ClosureResolver over a fixture repository.
type ClosureFactory func(t *testing.T) reviewrequest.ClosureResolver

// RunClosure runs each case of the ClosureResolver suite.
func RunClosure(t *testing.T, _ ClosureFactory) {
	t.Helper()
	run(t, closureCases())
}

// ClosureCaseNames returns the name of each case of the ClosureResolver
// suite, in order.
func ClosureCaseNames() []string { return names(closureCases()) }

func closureCases() []suiteCase {
	return pendingCases(
		"ClosureHoldsTheFilesOfTheUnitDirectory",
		"ClosureHoldsALocalModuleOutsideTheUnitDirectory",
		"ClosureHoldsTheLockFile",
		"ClosureFollowsASymlinkInsideTheRepository",
		"ClosureOfAnImportThatTheResolverCannotReadIsNotKnown",
		"ClosureOfARemoteModuleIsNotKnown",
		"ASymlinkOutOfTheRepositoryIsNotKnown",
		"AModuleSourceThatLeavesTheRepositoryIsNotKnown",
		"AnAbsolutePathIsNotKnown",
		"ASymlinkLoopIsNotKnown",
		"AClosureAboveTheSizeLimitIsNotKnown",
		"AClosureAboveTheDepthLimitIsNotKnown",
		"ClosureNeverReadsAFileOutsideTheRepository",
		"ClosureRefusesAReferenceThatIsNotAUnit",
		"ClosureRefusesAnInvalidCommit",
	)
}

// ConflictFactory returns a ConflictChecker for one subtest.
type ConflictFactory func(t *testing.T) reviewrequest.ConflictChecker

// conflictCase is one case of the ConflictChecker suite, with its body.
type conflictCase struct {
	name string
	test func(t *testing.T, checker reviewrequest.ConflictChecker)
}

// RunConflicts runs each case of the ConflictChecker suite. A nil factory
// skips each case: the suite has bodies, but no adapter is under test.
func RunConflicts(t *testing.T, factory ConflictFactory) {
	t.Helper()

	for _, tc := range conflictCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if factory == nil {
				skip(t)

				return
			}

			tc.test(t, factory(t))
		})
	}
}

// ConflictCaseNames returns the name of each case of the ConflictChecker
// suite, in order.
func ConflictCaseNames() []string {
	cases := conflictCases()
	out := make([]string, 0, len(cases))

	for _, tc := range cases {
		out = append(out, tc.name)
	}

	return out
}

func conflictCases() []conflictCase {
	return []conflictCase{
		{name: "TwoPlansOnSeparateResourcesAreDisjoint", test: twoPlansOnSeparateResourcesAreDisjoint},
		{name: "TwoPlansOnOneResourceConflict", test: twoPlansOnOneResourceConflict},
		{name: "APlanThatReadsAnOutputOfTheOtherConflicts", test: aPlanThatReadsAnOutputOfTheOtherConflicts},
		{name: "AProviderChangeIsNeverDisjoint", test: aProviderChangeIsNeverDisjoint},
		{name: "AReplaceWithItsClosureInItsOwnPlanIsDisjoint", test: aReplaceWithItsClosureInItsOwnPlanIsDisjoint},
		{
			name: "AReplaceWhoseClosureReachesTheOtherPlanConflicts",
			test: aReplaceWhoseClosureReachesTheOtherPlanConflicts,
		},
		{name: "AReaderOutsideTheWriteSetConflicts", test: aReaderOutsideTheWriteSetConflicts},
		{name: "AnUnprovenClosureConflicts", test: anUnprovenClosureConflicts},
		{name: "TheCheckIsTheSameInBothDirections", test: theCheckIsTheSameInBothDirections},
		{
			name: "ARenameThroughAMovedBlockOrAnAliasIsNeverDisjoint",
			test: aRenameThroughAMovedBlockOrAnAliasIsNeverDisjoint,
		},
		{name: "ADataSourceIsNeverDisjoint", test: aDataSourceIsNeverDisjoint},
		{name: "ADeleteIsNeverDisjoint", test: aDeleteIsNeverDisjoint},
		{name: "AChangeOfAParentResourceIsNeverDisjoint", test: aChangeOfAParentResourceIsNeverDisjoint},
		{name: "InlineRulesAndASeparateRuleResourceConflict", test: inlineRulesAndASeparateRuleResourceConflict},
		{name: "ForEachOverADataSourceIsNeverDisjoint", test: forEachOverADataSourceIsNeverDisjoint},
		{name: "RemoteStateOfAnUnmanagedUnitIsNeverDisjoint", test: remoteStateOfAnUnmanagedUnitIsNeverDisjoint},
		{name: "APulumiDynamicProviderIsNeverDisjoint", test: aPulumiDynamicProviderIsNeverDisjoint},
		{name: "DriftIsNeverDisjoint", test: driftIsNeverDisjoint},
		{name: "AReaderThatTheCheckCannotSeeIsAConflict", test: aReaderThatTheCheckCannotSeeIsAConflict},
		{name: "APlanWithNoUnitIsInvalid", test: aPlanWithNoUnitIsInvalid},
		{name: "APlanWithNoOperationsIsInvalid", test: aPlanWithNoOperationsIsInvalid},
		{name: "ResourcesNameOnlyTheCollidingResources", test: resourcesNameOnlyTheCollidingResources},
	}
}

// TwoPlansOnSeparateResourcesAreDisjoint proves the first disjoint case: two
// plans of create and update on separate addresses with no shared read.
func twoPlansOnSeparateResourcesAreDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate("aws_instance.a")))
	b := testPlan(t, fixturePlan(testCreate("aws_instance.b")))

	wantDisjoint(t, checker, a, b)
}

// TwoPlansOnOneResourceConflict proves that two writes of one address
// conflict.
func twoPlansOnOneResourceConflict(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)))
	b := testPlan(t, fixturePlan(testUpdate(testAddressWeb)))

	pair := wantConflict(t, checker, a, b)
	wantReason(t, pair.ab, reviewrequest.ReasonClosureReachesOtherPlan)
	wantReason(t, pair.ba, reviewrequest.ReasonClosureReachesOtherPlan)
	wantResources(t, pair.ab, testAddressWeb)
	wantResources(t, pair.ba, testAddressWeb)
}

// APlanThatReadsAnOutputOfTheOtherConflicts proves that a read of one plan
// of an address that the other plan writes is a conflict.
func aPlanThatReadsAnOutputOfTheOtherConflicts(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)))
	b := testPlan(t, fixturePlan(testUpdate(testAddressLogs)).withReads(testAddressWeb))

	pair := wantConflict(t, checker, a, b)
	wantResources(t, pair.ab, testAddressWeb)
	wantResources(t, pair.ba, testAddressWeb)
}

// AProviderChangeIsNeverDisjoint proves that a provider change is never
// proven disjoint.
func aProviderChangeIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate("provider.aws")))
	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// AReplaceWithItsClosureInItsOwnPlanIsDisjoint proves that a replacement
// whose closure stays in its own plan is disjoint.
func aReplaceWithItsClosureInItsOwnPlanIsDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := replacementWithReader(t)
	b := testPlan(t, fixturePlan(testUpdate(testAddressLogs)))

	wantDisjoint(t, checker, a, b)
}

// AReplaceWhoseClosureReachesTheOtherPlanConflicts proves that a replacement
// whose closure reaches the other plan conflicts and names both addresses.
func aReplaceWhoseClosureReachesTheOtherPlanConflicts(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := replacementWithReader(t)
	b := testPlan(t, fixturePlan(testUpdate(testAddressApp)).
		withReads(testAddressWeb).
		withEdges(reviewrequest.Edge{From: testAddressApp, To: testAddressWeb}))

	pair := wantConflict(t, checker, a, b)
	wantReason(t, pair.ab, reviewrequest.ReasonClosureReachesOtherPlan)
	wantResources(t, pair.ab, testAddressApp, testAddressWeb)
}

// AReaderOutsideTheWriteSetConflicts proves that a reader of a replaced
// instance that the plan does not change is a conflict.
func aReaderOutsideTheWriteSetConflicts(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testReplaceDeleteFirst(testAddressWeb)).
		withEdges(reviewrequest.Edge{From: testAddressApp, To: testAddressWeb}))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	pair := wantConflict(t, checker, a, b)
	wantReason(t, pair.ab, reviewrequest.ReasonClosureNotInWriteSet)
	wantResources(t, pair.ab, testAddressApp, testAddressWeb)
}

// AnUnprovenClosureConflicts proves that a closure that the checker cannot
// prove is a conflict.
func anUnprovenClosureConflicts(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testReplaceCreateFirst(testAddressWeb)).
		withUnresolved("module.app"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	pair := wantConflict(t, checker, a, b)
	wantReason(t, pair.ab, reviewrequest.ReasonClosureUnproven)
}

// TheCheckIsTheSameInBothDirections proves that Check(a, b) and Check(b, a)
// answer the same.
func theCheckIsTheSameInBothDirections(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := replacementWithReader(t)
	b := testPlan(t, fixturePlan(testUpdate(testAddressApp)).
		withReads(testAddressWeb).
		withEdges(reviewrequest.Edge{From: testAddressApp, To: testAddressWeb}))

	pair := wantConflict(t, checker, a, b)

	if pair.ab.Reason != pair.ba.Reason || !slices.Equal(pair.ab.Resources, pair.ba.Resources) {
		t.Fatalf("Check(a, b) = %+v, Check(b, a) = %+v, want the same answer", pair.ab, pair.ba)
	}
}

// ARenameThroughAMovedBlockOrAnAliasIsNeverDisjoint proves that a rename is
// never proven disjoint.
func aRenameThroughAMovedBlockOrAnAliasIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate("aws_instance.renamed")).
		withUnresolved("aws_instance.old"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// ADataSourceIsNeverDisjoint proves that a data source is never proven
// disjoint.
func aDataSourceIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)).
		withReads("data.aws_ami.ubuntu"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// ADeleteIsNeverDisjoint proves that a delete is never proven disjoint.
func aDeleteIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testDelete("aws_instance.old")))
	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	pair := wantConflict(t, checker, a, b)
	wantReason(t, pair.ab, reviewrequest.ReasonClosureUnproven)
	wantResources(t, pair.ab, "aws_instance.old")
}

// AChangeOfAParentResourceIsNeverDisjoint proves that a change of a parent
// resource is never proven disjoint.
func aChangeOfAParentResourceIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)).
		withUnresolved("module.app"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// InlineRulesAndASeparateRuleResourceConflict proves that an inline rule and
// a separate rule resource conflict through the read of the group.
func inlineRulesAndASeparateRuleResourceConflict(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate("aws_security_group.web")))
	b := testPlan(t, fixturePlan(testCreate("aws_security_group_rule.web")).
		withReads("aws_security_group.web"))

	wantConflict(t, checker, a, b)
}

// ForEachOverADataSourceIsNeverDisjoint proves that a for_each over a data
// source is never proven disjoint.
func forEachOverADataSourceIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)).
		withReads("data.aws_subnets.all"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// RemoteStateOfAnUnmanagedUnitIsNeverDisjoint proves that remote state of an
// unmanaged unit is never proven disjoint.
func remoteStateOfAnUnmanagedUnitIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)).
		withReads("data.terraform_remote_state.core"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// APulumiDynamicProviderIsNeverDisjoint proves that a Pulumi dynamic
// provider is never proven disjoint.
func aPulumiDynamicProviderIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate("provider.pulumi")))
	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// DriftIsNeverDisjoint proves that drift is never proven disjoint.
func driftIsNeverDisjoint(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)).
		withUnresolved("aws_instance.drifted"))

	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// AReaderThatTheCheckCannotSeeIsAConflict proves that an unseen reader is a
// conflict.
func aReaderThatTheCheckCannotSeeIsAConflict(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(testUpdate(testAddressWeb)).withUnseen(1))
	b := testPlan(t, fixturePlan(testCreate(testAddressLogs)))

	wantConflict(t, checker, a, b)
}

// APlanWithNoUnitIsInvalid proves that a plan with no unit is invalid.
func aPlanWithNoUnitIsInvalid(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	valid := testPlan(t, fixturePlan(testCreate(testAddressLogs)))
	plan := reviewrequest.PlanClosure{
		Unit:          identity.Object{},
		Operations:    valid.Operations,
		Closure:       nil,
		UnseenReaders: 0,
		Graph:         valid.Graph,
	}

	if _, err := checker.Check(t.Context(), plan, valid); !errors.Is(err, reviewrequest.ErrInvalid) {
		t.Fatalf("Check() error = %v, want ErrInvalid", err)
	}
}

// APlanWithNoOperationsIsInvalid proves that a plan with no operation is
// invalid.
func aPlanWithNoOperationsIsInvalid(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	valid := testPlan(t, fixturePlan(testCreate(testAddressLogs)))
	plan := reviewrequest.PlanClosure{
		Unit:          valid.Unit,
		Operations:    nil,
		Closure:       nil,
		UnseenReaders: 0,
		Graph:         reviewrequest.PlanGraph{},
	}

	if _, err := checker.Check(t.Context(), plan, valid); !errors.Is(err, reviewrequest.ErrInvalid) {
		t.Fatalf("Check() error = %v, want ErrInvalid", err)
	}
}

// ResourcesNameOnlyTheCollidingResources proves that the result names only
// the colliding resources.
func resourcesNameOnlyTheCollidingResources(t *testing.T, checker reviewrequest.ConflictChecker) {
	t.Helper()

	a := testPlan(t, fixturePlan(
		testUpdate("aws_instance.a"),
		testUpdate("aws_instance.b"),
	))

	b := testPlan(t, fixturePlan(
		testUpdate("aws_instance.b"),
		testCreate("aws_s3_bucket.c"),
	))

	pair := wantConflict(t, checker, a, b)
	wantResources(t, pair.ab, "aws_instance.b")
	wantResources(t, pair.ba, "aws_instance.b")
}

// planFixture is the input of one plan of a case.
type planFixture struct {
	ops        []reviewrequest.Operation
	reads      []string
	edges      []reviewrequest.Edge
	unresolved []string
	unseen     int
}

// fixturePlan returns a fixture with the operations and the empty other
// fields.
func fixturePlan(ops ...reviewrequest.Operation) planFixture {
	return planFixture{
		ops:        ops,
		reads:      nil,
		edges:      nil,
		unresolved: nil,
		unseen:     0,
	}
}

// withReads returns the fixture with the read set.
func (f planFixture) withReads(reads ...string) planFixture {
	f.reads = reads

	return f
}

// withEdges returns the fixture with the dependency edges.
func (f planFixture) withEdges(edges ...reviewrequest.Edge) planFixture {
	f.edges = edges

	return f
}

// withUnresolved returns the fixture with the unresolved tokens.
func (f planFixture) withUnresolved(tokens ...string) planFixture {
	f.unresolved = tokens

	return f
}

// withUnseen returns the fixture with the unseen reader count.
func (f planFixture) withUnseen(count int) planFixture {
	f.unseen = count

	return f
}

// testPlan returns the plan closure of a fixture, and fails when the fixture
// is not valid.
func testPlan(t *testing.T, spec planFixture) reviewrequest.PlanClosure {
	t.Helper()

	graph, err := reviewrequest.NewPlanGraph(spec.ops, spec.reads, spec.edges, spec.unresolved)
	if err != nil {
		t.Fatalf("NewPlanGraph: %v", err)
	}

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return reviewrequest.PlanClosure{
		Unit:          unit,
		Operations:    spec.ops,
		Closure:       nil,
		UnseenReaders: spec.unseen,
		Graph:         graph,
	}
}

// replacementWithReader returns a plan that replaces aws_instance.web and
// updates its reader aws_instance.app.
func replacementWithReader(t *testing.T) reviewrequest.PlanClosure {
	t.Helper()

	return testPlan(t, fixturePlan(
		testReplaceDeleteFirst(testAddressWeb),
		testUpdate(testAddressApp),
	).withEdges(reviewrequest.Edge{From: testAddressApp, To: testAddressWeb}))
}

// testCreate returns a create operation.
func testCreate(address string) reviewrequest.Operation {
	return reviewrequest.Operation{Address: address, Kind: reviewrequest.OperationCreate}
}

// testUpdate returns an update operation.
func testUpdate(address string) reviewrequest.Operation {
	return reviewrequest.Operation{Address: address, Kind: reviewrequest.OperationUpdate}
}

// testDelete returns a delete operation.
func testDelete(address string) reviewrequest.Operation {
	return reviewrequest.Operation{Address: address, Kind: reviewrequest.OperationDelete}
}

// testReplaceCreateFirst returns a create-first replace operation.
func testReplaceCreateFirst(address string) reviewrequest.Operation {
	return reviewrequest.Operation{Address: address, Kind: reviewrequest.OperationReplaceCreateFirst}
}

// testReplaceDeleteFirst returns a delete-first replace operation.
func testReplaceDeleteFirst(address string) reviewrequest.Operation {
	return reviewrequest.Operation{Address: address, Kind: reviewrequest.OperationReplaceDeleteFirst}
}

// checkPair is the result of Check in both directions.
type checkPair struct {
	ab reviewrequest.ConflictResult
	ba reviewrequest.ConflictResult
}

// checkBoth calls Check in both directions.
func checkBoth(
	t *testing.T, checker reviewrequest.ConflictChecker, a, b reviewrequest.PlanClosure,
) checkPair {
	t.Helper()

	ab, err := checker.Check(t.Context(), a, b)
	if err != nil {
		t.Fatalf("Check(a, b) error = %v", err)
	}

	ba, err := checker.Check(t.Context(), b, a)
	if err != nil {
		t.Fatalf("Check(b, a) error = %v", err)
	}

	return checkPair{ab: ab, ba: ba}
}

// wantDisjoint proves that both directions are disjoint.
func wantDisjoint(t *testing.T, checker reviewrequest.ConflictChecker, a, b reviewrequest.PlanClosure) {
	t.Helper()

	pair := checkBoth(t, checker, a, b)
	if !pair.ab.Disjoint || !pair.ba.Disjoint {
		t.Fatalf("Check(a, b) = %+v, Check(b, a) = %+v, want disjoint", pair.ab, pair.ba)
	}
}

// wantConflict proves that both directions are a conflict.
func wantConflict(
	t *testing.T, checker reviewrequest.ConflictChecker, a, b reviewrequest.PlanClosure,
) checkPair {
	t.Helper()

	pair := checkBoth(t, checker, a, b)
	if pair.ab.Disjoint || pair.ba.Disjoint {
		t.Fatalf("Check(a, b) = %+v, Check(b, a) = %+v, want a conflict", pair.ab, pair.ba)
	}

	return pair
}

// wantReason proves the reason of one conflict result.
func wantReason(t *testing.T, res reviewrequest.ConflictResult, reason string) {
	t.Helper()

	if res.Reason != reason {
		t.Fatalf("reason = %q, want %q", res.Reason, reason)
	}
}

// wantResources proves the resources of one conflict result.
func wantResources(t *testing.T, res reviewrequest.ConflictResult, want ...string) {
	t.Helper()

	slices.Sort(want)
	want = slices.Compact(want)

	if !slices.Equal(res.Resources, want) {
		t.Fatalf("resources = %v, want %v", res.Resources, want)
	}
}
