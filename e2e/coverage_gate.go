//go:build e2e

package e2e

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// coverageGateConfig holds no gate, no access limit, no approval default, no
// approval rule, no path set and no ownership rule: the route table needs a gate configuration
// service, and the coverage gate never serves a request.
type coverageGateConfig struct{}

func (coverageGateConfig) Expect(_ context.Context, scope gate.Scope) (gate.Scope, error) {
	return scope, nil
}

func (coverageGateConfig) ApprovalDefault(context.Context, gate.Scope) (gate.ApprovalDefault, error) {
	return gate.ApprovalDefault{}, gate.ErrNotFound
}

func (coverageGateConfig) PutApprovalDefault(
	context.Context, gate.ApprovalDefault, int64, audit.Entry,
) (gate.ApprovalDefault, error) {
	return gate.ApprovalDefault{}, gate.ErrNotFound
}

func (coverageGateConfig) DeleteApprovalDefault(context.Context, gate.Scope, int64, audit.Entry) error {
	return gate.ErrNotFound
}

func (coverageGateConfig) ApprovalRules(context.Context, gate.Scope) ([]gate.ApprovalRule, error) {
	return nil, nil
}

func (coverageGateConfig) ApprovalRule(context.Context, gate.Scope, gate.ID) (gate.ApprovalRule, error) {
	return gate.ApprovalRule{}, gate.ErrNotFound
}

func (coverageGateConfig) PutApprovalRule(
	context.Context, gate.ApprovalRule, int64, audit.Entry,
) (gate.ApprovalRule, error) {
	return gate.ApprovalRule{}, gate.ErrNotFound
}

func (coverageGateConfig) DeleteApprovalRule(context.Context, gate.ObjectRef, audit.Entry) error {
	return gate.ErrNotFound
}

func (coverageGateConfig) Gates(context.Context, gate.Scope) ([]gate.Gate, error) {
	return nil, nil
}

func (coverageGateConfig) Gate(context.Context, gate.Scope, gate.ID) (gate.Gate, error) {
	return gate.Gate{}, gate.ErrNotFound
}

func (coverageGateConfig) GateWarnings(context.Context, gate.Gate) ([]string, error) {
	return nil, nil
}

func (coverageGateConfig) PutGate(context.Context, gate.Gate, int64, string, audit.Entry) (gate.Gate, error) {
	return gate.Gate{}, gate.ErrNotFound
}

func (coverageGateConfig) DeleteGate(context.Context, gate.ObjectRef, string, audit.Entry) error {
	return gate.ErrNotFound
}

func (coverageGateConfig) AccessLimits(context.Context, gate.Scope) ([]gate.AccessLimit, error) {
	return nil, nil
}

func (coverageGateConfig) AccessLimit(context.Context, gate.Scope, gate.ID) (gate.AccessLimit, error) {
	return gate.AccessLimit{}, gate.ErrNotFound
}

func (coverageGateConfig) PutAccessLimit(
	context.Context, gate.AccessLimit, int64, identity.Principal, audit.Entry,
) (gate.AccessLimit, error) {
	return gate.AccessLimit{}, gate.ErrNotFound
}

func (coverageGateConfig) DeleteAccessLimit(context.Context, gate.ObjectRef, audit.Entry) error {
	return gate.ErrNotFound
}

// approvalRuleCoveringTest names the test that proves the approval default and
// approval rule routes instead of a CLI: no CLI sets an approval rule.
const approvalRuleCoveringTest = "TestApprovalRules"

// approvalRuleAllowEntries returns the routes of the approval defaults and the
// approval rules of a namespace, of a collection and of a unit, and the routes
// of the approval rules of the installation. The steps of
// approvalRuleCoveringTest drive each one through the real server on each
// store.
func approvalRuleAllowEntries() []AllowEntry {
	reason := "Operator and console route: no CLI manages approval rules. " +
		"The harness step calls it through the real server and checks the answer."

	const namespacePath = "/api/dustpan/v1/namespaces/{namespace}"

	scopes := []string{
		namespacePath,
		namespacePath + "/collections/{collection}",
		namespacePath + "/units/by-name/{tool}/{name}",
	}

	var out []AllowEntry

	add := func(method, path string) {
		out = append(out, AllowEntry{
			Method: method, Path: path, CoveringTest: approvalRuleCoveringTest, Reason: reason,
		})
	}

	for _, scope := range scopes {
		add(http.MethodGet, scope+"/approval-default")
		add(http.MethodPut, scope+"/approval-default")
		add(http.MethodDelete, scope+"/approval-default")
	}

	for _, scope := range append(scopes, installationPath) {
		add(http.MethodGet, scope+"/approval-rules")
		add(http.MethodGet, scope+"/approval-rules/{id}")
		add(http.MethodPut, scope+"/approval-rules/{id}")
		add(http.MethodDelete, scope+"/approval-rules/{id}")
	}

	return out
}

// installationPath is the scope of the routes of the installation.
const installationPath = "/api/dustpan/v1"

// pathSetCoveringTest names the test that proves the path set routes instead of
// a CLI: no CLI sets a path set.
const pathSetCoveringTest = "TestPathSetRoutes"

// pathSetAllowEntries returns the routes of the path sets of the four scope
// levels.
func pathSetAllowEntries() []AllowEntry {
	return scopedObjectAllowEntries("path-sets", pathSetCoveringTest)
}

// ownershipRuleCoveringTest names the test that proves the ownership rule routes
// instead of a CLI: no CLI sets an ownership rule.
const ownershipRuleCoveringTest = "TestOwnershipRuleRoutes"

// ownershipRuleAllowEntries returns the routes of the ownership rules of the four
// scope levels.
func ownershipRuleAllowEntries() []AllowEntry {
	return scopedObjectAllowEntries("ownership-rules", ownershipRuleCoveringTest)
}

// scopedObjectAllowEntries returns the routes of the objects of segment of the
// four scope levels, which test proves.
func scopedObjectAllowEntries(segment, test string) []AllowEntry {
	const namespacePath = "/api/dustpan/v1/namespaces/{namespace}"

	list := "/" + segment
	item := list + "/{id}"

	reason := "Operator and console route: no CLI manages these objects. " +
		"The harness step calls it through the real server and checks the answer."

	scopes := []string{
		namespacePath,
		namespacePath + "/collections/{collection}",
		namespacePath + "/units/by-name/{tool}/{name}",
		installationPath,
	}
	routes := []struct{ method, path string }{
		{http.MethodGet, list}, {http.MethodGet, item}, {http.MethodPut, item}, {http.MethodDelete, item},
	}
	out := make([]AllowEntry, 0, len(scopes)*len(routes))

	for _, scope := range scopes {
		for _, r := range routes {
			out = append(out, AllowEntry{
				Method: r.method, Path: scope + r.path, CoveringTest: test, Reason: reason,
			})
		}
	}

	return out
}

// gateObjectCoveringTest names the test that proves the gate and access limit
// routes instead of a CLI: no CLI sets a gate.
const gateObjectCoveringTest = "TestGateRoutes"

// gateObjectAllowEntries returns the routes of the gates and the access limits
// of a namespace, a collection, a unit and the installation, plus the namespace
// starter pack list and install. Each covering test uses the real server.
func gateObjectAllowEntries() []AllowEntry {
	reason := "Operator and console route: no CLI manages gates or access limits. " +
		"The harness step calls it through the real server and checks the answer."

	const namespacePath = "/api/dustpan/v1/namespaces/{namespace}"

	bases := []string{
		namespacePath,
		namespacePath + "/collections/{collection}",
		namespacePath + "/units/by-name/{tool}/{name}",
		installationPath,
	}

	const item = "/{id}"

	const testReason = "Neither CLI knows the starter gate packs. The test calls the route on each store."

	// TestGatePackCatalog lists the packs with a personal token before and after
	// grant removal, and installs one.
	packs := []AllowEntry{
		{
			Method: http.MethodGet, Path: namespacePath + "/gate-packs",
			CoveringTest: "TestGatePackCatalog", Reason: testReason,
		},
		{
			Method: http.MethodPost, Path: namespacePath + "/gate-packs/{id}/install",
			CoveringTest: "TestGatePackCatalog", Reason: testReason,
		},
	}

	out := make([]AllowEntry, 0, 2*4*len(bases)+len(packs))
	out = append(out, packs...)

	for _, base := range bases {
		for _, kind := range []string{"/gates", "/access-limits"} {
			for _, r := range []struct{ method, suffix string }{
				{http.MethodGet, ""}, {http.MethodGet, item}, {http.MethodPut, item}, {http.MethodDelete, item},
			} {
				out = append(out, AllowEntry{
					Method:       r.method,
					Path:         base + kind + r.suffix,
					CoveringTest: gateObjectCoveringTest,
					Reason:       reason,
				})
			}
		}
	}

	return out
}

func (coverageGateConfig) PathSets(context.Context, gate.Scope) ([]gate.PathSet, error) {
	return nil, nil
}

func (coverageGateConfig) PathSet(context.Context, gate.Scope, gate.ID) (gate.PathSet, error) {
	return gate.PathSet{}, gate.ErrNotFound
}

func (coverageGateConfig) PutPathSet(
	context.Context, gate.PathSet, int64, string, audit.Entry,
) (gate.PathSet, error) {
	return gate.PathSet{}, gate.ErrNotFound
}

func (coverageGateConfig) DeletePathSet(context.Context, gate.ObjectRef, string, audit.Entry) error {
	return gate.ErrNotFound
}

func (coverageGateConfig) OwnershipRules(context.Context, gate.Scope) ([]gate.OwnershipRule, error) {
	return nil, nil
}

func (coverageGateConfig) OwnershipRule(context.Context, gate.Scope, gate.ID) (gate.OwnershipRule, error) {
	return gate.OwnershipRule{}, gate.ErrNotFound
}

func (coverageGateConfig) PutOwnershipRule(
	context.Context, gate.OwnershipRule, int64, audit.Entry,
) (gate.OwnershipRule, error) {
	return gate.OwnershipRule{}, gate.ErrNotFound
}

func (coverageGateConfig) DeleteOwnershipRule(context.Context, gate.ObjectRef, audit.Entry) error {
	return gate.ErrNotFound
}
