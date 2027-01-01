// Package limittest gives the tests of a list an authorizer under one access limit, with
// the real policy engine and no database. The binary never links it.
package limittest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Hidden is the collection that HideCollection hides.
const Hidden = "hidden"

// ErrBroken is the error of the engine for the object Limit.Broken. An answer must not
// show its text.
var ErrBroken = errors.New("limit-engine-canary")

// Limit is one access limit of the installation.
type Limit struct {
	// InHidden puts a unit in the collection Hidden. Nil puts no unit in it.
	InHidden func(unit identity.Object) bool
	// Policy is the text of the limit.
	Policy string
	// Broken is the text of an object for which the engine fails. Empty means none.
	Broken string
	// Purged is the text of a unit that is neither live nor deleted. Empty means none.
	Purged string
	// Actions are the actions that the engine knows.
	Actions []string
}

// HideCollection returns the text of a limit that forbids action on each unit of the
// collection Hidden.
func HideCollection(action string) string {
	return `forbid (principal, action == OpenDustpan::Action::"` + action + `", resource)
when { context.unit.collection == "` + Hidden + `" };`
}

// Fixture holds the authorizer under test. Pass the original port to
// consumers so they can also use its optional methods, such as Probe.
type Fixture struct {
	Authorizer identity.Authorizer
}

// New puts inner under the limit l.
func New(t *testing.T, inner identity.Authorizer, l Limit) Fixture {
	t.Helper()

	ports := ports{limit: l}

	svc, err := gate.NewService(gate.ServiceConfig{
		Store:      store{Store: nil, policy: l.Policy},
		Engine:     engine{Engine: cedargo.New(cedargo.WithAccessActions(l.Actions...)), broken: l.Broken},
		Producers:  nil,
		Units:      ports,
		Subjects:   ports,
		Fences:     ports,
		Namespaces: func(context.Context) ([]namespace.Name, error) { return nil, nil },
		KindReader: ports,
		IsDev:      principal.IsDevSubject,
		BreakGlass: nil,
		Authorizer: nil,
		Now:        nil,
		Log:        slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("gate service: %v", err)
	}

	return Fixture{Authorizer: gate.LimitedAuthorizer(inner, svc)}
}

// store is a gate store that holds one limit of the installation.
type store struct {
	gate.Store

	policy string
}

// HasAccessLimits implements gate.ConfigReader.
func (store) HasAccessLimits(context.Context) (bool, error) { return true, nil }

// Snapshot implements gate.ConfigReader.
func (s store) Snapshot(_ context.Context, scopes []gate.Scope) (gate.Config, error) {
	var cfg gate.Config

	if slices.Contains(scopes, gate.InstallationScope()) {
		cfg.AccessLimits = []gate.AccessLimit{
			{Scope: gate.InstallationScope(), ID: "hide", Version: 1, Policy: s.policy},
		}
	}

	return cfg, nil
}

// engine fails for the object broken.
type engine struct {
	gate.Engine

	broken string
}

// Evaluate implements gate.Engine.
func (e engine) Evaluate(ctx context.Context, set gate.PolicySet, requests []gate.Request) ([]gate.Answer, error) {
	for i := range requests {
		if e.broken != "" && requests[i].Resource.String() == e.broken {
			return nil, ErrBroken
		}
	}

	return e.Engine.Evaluate(ctx, set, requests)
}

// ports serves the small ports of the gate service.
type ports struct{ limit Limit }

// Unit implements gate.UnitSource.
func (p ports) Unit(_ context.Context, unit identity.Object) (gate.UnitInfo, error) {
	info := gate.UnitInfo{Current: unit, Collection: "", Labels: nil}

	// The server gives a unit with its stable ID.
	if unit.UnitID() == "" {
		info.Current = unit.WithUnitID("id of " + unit.UnitName())
	}

	// The server gives the same error for the facts of a purged unit.
	if p.limit.Purged != "" && unit.String() == p.limit.Purged {
		return info, fmt.Errorf("facts of deleted unit %s: %w", unit, inventory.ErrNotFound)
	}

	if p.limit.InHidden != nil && p.limit.InHidden(unit) {
		info.Collection = Hidden
	}

	return info, nil
}

// Subject implements gate.SubjectSource.
func (ports) Subject(_ context.Context, p identity.Principal) (gate.Subject, error) {
	var s gate.Subject

	s.ID, s.PrincipalID = p.Subject, "prn-"+p.Subject
	s.Kind, s.Credential = gate.PrincipalPerson, gate.CredentialAccessToken

	return s, nil
}

// Fence implements gate.FenceSource.
func (ports) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	return namespace.Fence{Namespace: ns, FailoverVersion: 1}, nil
}

// ReadKind implements gate.KindReader.
func (ports) ReadKind(context.Context) (string, error) { return "production", nil }
