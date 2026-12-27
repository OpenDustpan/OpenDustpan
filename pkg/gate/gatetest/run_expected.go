package gatetest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
)

// expected returns scope with the ID of its live object as the expected ID.
func (e *env) expected(scope gate.Scope) gate.Scope {
	e.t.Helper()

	id, err := e.h.Store.ObjectID(e.t.Context(), scope)
	mustNil(e.t, "ObjectID("+scope.Key()+")", err)

	out, err := scope.Expect(id)
	mustNil(e.t, "Expect("+id+")", err)

	return out
}

// goneScope is a scope whose object the case deletes and makes again.
type goneScope struct {
	want  error
	scope gate.Scope
	// remove deletes the object of the scope, and again makes a new one with the name.
	remove, again func()
}

// goneScopes returns the collection staging, which holds no unit, and the unit web/prod.
func (e *env) goneScopes(l lifecycle) []goneScope {
	ctx, staging := e.t.Context(), collection.Name("staging")

	return []goneScope{
		{
			want: gate.ErrCollectionNotFound, scope: e.fx.staging,
			remove: func() { mustNil(e.t, "DeleteCollection", l.DeleteCollection(ctx, "acme", staging)) },
			again:  func() { mustNil(e.t, "CreateCollection", l.CreateCollection(ctx, "acme", staging)) },
		},
		{
			want: gate.ErrUnitNotFound, scope: e.fx.webProd,
			remove: func() { e.deleteUnit(l, e.fx.webProd) },
			again:  func() { e.recreateUnit(l, e.fx.webProd) },
		},
	}
}

func caseExpectedIDLive(t *testing.T, e *env) {
	t.Helper()

	e.lifecycle()

	k := allKinds(t, e.h.Store)[0]

	for _, scope := range []gate.Scope{e.fx.prod, e.fx.webProd} {
		if _, err := k.put(e, e.expected(scope), "a", "one", 0); err != nil {
			t.Errorf("Put(%s) with the ID of the live object = %v, want nil", scope, err)
		}

		wantObjects(t, e, k, scope, 1)
	}

	if a, b := e.expected(e.fx.prod), e.expected(e.fx.staging); a.ExpectedID() == b.ExpectedID() {
		t.Errorf("two collections have one ID %q", a.ExpectedID())
	}

	for scope, want := range map[gate.Scope]error{
		e.fx.ghost:                             gate.ErrNotFound,
		gate.CollectionScope("acme", "ghosts"): gate.ErrNotFound,
		gate.CollectionScope("globex", "prod"): gate.ErrNotFound,
		e.fx.acme:                              gate.ErrInvalid,
		e.fx.installation:                      gate.ErrInvalid,
	} {
		_, err := e.h.Store.ObjectID(t.Context(), scope)
		wantErr(t, "ObjectID("+scope.Key()+")", err, want)
	}
}

func caseExpectedIDNewObject(t *testing.T, e *env, k kindOps) {
	t.Helper()

	l := e.lifecycle()

	for _, g := range e.goneScopes(l) {
		old := e.expected(g.scope)

		g.remove()

		_, err := k.put(e, old, "a", "one", 0)
		wantErr(t, "Put with no object of the name", err, g.want)

		g.again()

		_, err = k.put(e, old, "a", "one", 0)
		wantErr(t, "Put with a new object of the name", err, g.want)
		wantObjects(t, e, k, g.scope, 0)

		v, err := k.put(e, g.scope, "a", "one", 0)
		mustNil(t, "Put to the new object", err)

		ref := gate.ObjectRef{Scope: old, ID: "a", Version: v}
		wantErr(t, "Delete with a new object of the name", k.del(e, ref, e.fence(old), e.entry(old)), g.want)
		wantObjects(t, e, k, g.scope, v)
	}
}

func caseSettingsExpectedID(t *testing.T, e *env) {
	t.Helper()

	l, ctx := e.lifecycle(), t.Context()
	settings := e.h.Store.Settings()

	for _, g := range e.goneScopes(l) {
		old := e.expected(g.scope)

		g.remove()
		g.again()

		_, err := settings.PutApprovalDefault(ctx, approvalDefault(old, 1), 0, e.fence(old), e.entry(old))
		wantErr(t, "PutApprovalDefault with a new object of the name", err, g.want)

		_, err = settings.ApprovalDefault(ctx, g.scope)
		wantErr(t, "ApprovalDefault of the new object", err, gate.ErrNotFound)

		v, err := settings.PutApprovalDefault(ctx, approvalDefault(g.scope, 1), 0, e.fence(old), e.entry(old))
		mustNil(t, "PutApprovalDefault to the new object", err)

		err = settings.DeleteApprovalDefault(ctx, old, v, e.fence(old), e.entry(old))
		wantErr(t, "DeleteApprovalDefault with a new object of the name", err, g.want)
	}
}
