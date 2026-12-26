package gate

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// CheckUserNameForTest is checkUserName, for the tests of the black-box
// package gate_test.
func CheckUserNameForTest(name string) error {
	return checkUserName(name)
}

// ReadApproverPolicyForTest is readApproverPolicy, for the tests of the
// black-box package gate_test.
func ReadApproverPolicyForTest(ctx context.Context, kinds KindReader, isDev DevSubjectMatcher) (ApproverPolicy, error) {
	return readApproverPolicy(ctx, kinds, isDev)
}

// PrepareGateForTest is prepare with the audit names of a gate set, for the
// tests of the black-box package gate_test.
func (s *ConfigService) PrepareGateForTest(
	ctx context.Context, scope Scope, e audit.Entry,
) (namespace.Fence, audit.Entry, error) {
	return s.prepare(ctx, scope, e, scope.Key()+"/gates/x", writeSetGate)
}

// PrepareApprovalDefaultForTest is prepare with the audit names of an approval
// default set, which the installation has no name for.
func (s *ConfigService) PrepareApprovalDefaultForTest(
	ctx context.Context, scope Scope, e audit.Entry,
) (namespace.Fence, audit.Entry, error) {
	return s.prepare(ctx, scope, e, scope.Key()+"/approval-default", writeSetApprovalDefault)
}

// ChangedPaths exposes the paths of a change to black-box tests.
type ChangedPaths = changedPaths

// PathList exposes the list that a source gives to black-box tests.
type PathList = pathList

// The limits of a list of changed paths, for black-box tests.
const (
	MaxChangedPaths      = maxChangedPaths
	MaxChangedPathsBytes = maxChangedPathsBytes
	MaxChangedPathBytes  = maxChangedPathBytes
)

// NewChangedPathsForTest exposes the check of a list of changed paths.
func NewChangedPathsForTest(list PathList) (ChangedPaths, error) { return newChangedPaths(list) }

// ComputePathFactsForTest exposes the path facts of a change.
func ComputePathFactsForTest(ctx context.Context, changed ChangedPaths, sets []PathSet) (PathFacts, error) {
	return computePathFacts(ctx, changed, sets)
}

// MatchRunsForTest exposes the matcher of patterns with stars.
func MatchRunsForTest(m, n int, star func(i int) bool, one func(i, j int) bool) bool {
	return matchRuns(m, n, star, one)
}
