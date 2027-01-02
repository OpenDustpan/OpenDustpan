package inventory_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// memCollections is an in-memory collection.Store. It holds the units that
// the test declares, so a move can name them.
type memCollections struct {
	collections map[string]collection.Name // key: namespace/name key
	members     map[collection.UnitRef]collection.Name
	units       map[collection.UnitRef]bool
	unitIDs     map[collection.UnitRef]string
	entries     []audit.Entry
	// ruleNamed holds the keys of the collections that a placement rule names.
	// A delete of one fails with collection.ErrRuleNames.
	ruleNamed map[string]bool
}

func newMemCollections() *memCollections {
	return &memCollections{
		collections: map[string]collection.Name{},
		members:     map[collection.UnitRef]collection.Name{},
		units:       map[collection.UnitRef]bool{},
		unitIDs:     map[collection.UnitRef]string{},
		entries:     nil,
		ruleNamed:   map[string]bool{},
	}
}

func collectionKey(ns namespace.Name, name collection.Name) string {
	return ns.String() + "/" + name.Key()
}

func (m *memCollections) CreateCollection(
	_ context.Context, c collection.Collection, _ namespace.Fence, e audit.Entry,
) error {
	m.entries = append(m.entries, e)

	key := collectionKey(c.Ref.Namespace, c.Ref.Name)
	if _, ok := m.collections[key]; ok {
		return collection.ErrAlreadyExists
	}

	m.collections[key] = c.Ref.Name

	return nil
}

func (m *memCollections) GetCollection(_ context.Context, ref collection.Ref) (collection.Collection, error) {
	name, ok := m.collections[collectionKey(ref.Namespace, ref.Name)]
	if !ok {
		return collection.Collection{}, collection.ErrNotFound
	}

	return collection.Collection{
		CreatedAt: changeTime(),
		ID:        "col-" + name.Key(),
		Ref:       collection.Ref{Namespace: ref.Namespace, Name: name},
	}, nil
}

func (m *memCollections) ListCollections(ctx context.Context, ns namespace.Name) ([]collection.Collection, error) {
	out := make([]collection.Collection, 0)
	for key, name := range m.collections {
		if key != collectionKey(ns, name) {
			continue
		}
		c, err := m.GetCollection(ctx, collection.Ref{Namespace: ns, Name: name})
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

type listedCollection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func TestCollectionListAnswersTheID(t *testing.T) {
	t.Parallel()

	f := newMoveFixture(t, selectiveAuthorizer{deny: nil})
	base := "/api/dustpan/v1/namespaces/acme/collections"
	code, body := placementCall(t, f.handler, http.MethodGet, base, "")
	expectStatus(t, code, body, http.StatusOK)

	var doc struct {
		Collections []listedCollection `json:"collections"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Collections) != 2 {
		t.Fatalf("list has %d collections, want 2", len(doc.Collections))
	}
	for _, c := range doc.Collections {
		if c.ID != "col-"+c.Name {
			t.Errorf("collection %q has ID %q, want its stored ID", c.Name, c.ID)
		}
		code, body = placementCall(t, f.handler, http.MethodGet, base+"/"+c.Name, "")
		expectStatus(t, code, body, http.StatusOK)
		if got := idOf(t, body); got != "col-"+c.Name {
			t.Errorf("read ID = %q, want the stored ID", got)
		}
	}
}

func (m *memCollections) DeleteCollection(
	_ context.Context, ref collection.Ref, _ namespace.Fence, e audit.Entry,
) error {
	m.entries = append(m.entries, e)

	key := collectionKey(ref.Namespace, ref.Name)
	if _, ok := m.collections[key]; !ok {
		return collection.ErrNotFound
	}

	if m.ruleNamed[key] {
		return collection.ErrRuleNames
	}

	for _, name := range m.members {
		if name.Key() == ref.Name.Key() {
			return collection.ErrNotEmpty
		}
	}

	delete(m.collections, key)

	return nil
}

func (m *memCollections) SetUnitCollection(
	_ context.Context, mv collection.Move, _ namespace.Fence, e audit.Entry,
) error {
	m.entries = append(m.entries, e)

	if !m.units[mv.Unit] {
		return collection.ErrUnitNotFound
	}

	if _, ok := m.collections[collectionKey(mv.To.Namespace, mv.To.Name)]; !ok {
		return collection.ErrNotFound
	}

	if mv.ToID != "col-"+mv.To.Name.Key() {
		return collection.ErrCollectionChanged
	}

	if m.members[mv.Unit].Key() != mv.From.Key() {
		return collection.ErrCollectionChanged
	}

	m.members[mv.Unit] = mv.To.Name

	return nil
}

func (m *memCollections) ListCollectionUnitIDs(_ context.Context, ref collection.Ref, _ string) ([]string, error) {
	if _, ok := m.collections[collectionKey(ref.Namespace, ref.Name)]; !ok {
		return nil, collection.ErrNotFound
	}

	return []string{}, nil
}

func (m *memCollections) UnitCollection(
	_ context.Context, unit collection.UnitRef, id string,
) (collection.Ref, error) {
	if id != "" {
		var match collection.UnitRef
		found := false
		for candidate, candidateID := range m.unitIDs {
			if candidateID == id && candidate.Namespace == unit.Namespace && candidate.Tool == unit.Tool {
				match, found = candidate, true
				break
			}
		}
		if !found {
			return collection.Ref{}, collection.ErrUnitNotFound
		}
		unit = match
	}

	if !m.units[unit] {
		return collection.Ref{}, collection.ErrUnitNotFound
	}

	name, ok := m.members[unit]
	if !ok {
		return collection.Ref{}, collection.ErrNoCollection
	}

	return collection.Ref{Namespace: unit.Namespace, Name: name}, nil
}

// testCollectionService returns a collection service over an in-memory store.
// It serves the collection routes of a handler under test.
func testCollectionService(t *testing.T, ns namespace.Store) *collection.Service {
	t.Helper()

	svc, err := collection.NewService(collection.Config{Store: newMemCollections(), Namespaces: ns, Now: nil})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	return svc
}

// objectDenier denies one action on one object and allows the rest.
type objectDenier struct {
	action identity.Action
	object string
}

func (d objectDenier) Authorize(
	_ context.Context,
	p identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	if action == d.action && obj.String() == d.object {
		return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
	}

	return nil
}

// ListObjects gives an administrator every object and any other principal none.
func (objectDenier) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// moveFixture is a namespace with two collections and one unit in "old".
type moveFixture struct {
	handler  http.Handler
	store    *memCollections
	unitRef  collection.UnitRef
	unitText string
	audit    *testAudit
}

func newMoveFixture(t *testing.T, authz identity.Authorizer) moveFixture {
	t.Helper()
	return newMoveFixtureWith(t, authz, allowMoves{})
}

// newMoveFixtureWith is newMoveFixture with the move checker moves.
func newMoveFixtureWith(t *testing.T, authz identity.Authorizer, moves apiinventory.MoveChecker) moveFixture {
	t.Helper()

	return newMoveFixtureWithSessions(t, authz, moves, nil)
}

// newMoveFixtureWithSessions is newMoveFixtureWith with the session cookie
// check sessions.
func newMoveFixtureWithSessions(
	t *testing.T, authz identity.Authorizer, moves apiinventory.MoveChecker, sessions *sessionauth.Checker,
) moveFixture {
	t.Helper()

	return newMoveFixtureFull(t, authz, moves, sessions, nil)
}

// newMoveFixtureFull is newMoveFixtureWithSessions with the manual lock service
// locks, which is nil for a handler with no manual locks.
func newMoveFixtureFull(
	t *testing.T,
	authz identity.Authorizer,
	moves apiinventory.MoveChecker,
	sessions *sessionauth.Checker,
	lockSvc func(namespace.Store) *manuallock.Service,
) moveFixture {
	t.Helper()

	nsStore := &memNamespaceStore{namespaces: map[namespace.Name]namespace.Namespace{}}
	seedNamespace(t, nsStore)

	store := newMemCollections()
	unit := collection.UnitRef{Namespace: "acme", Tool: "pulumi", Name: "web/prod"}
	store.units[unit] = true
	store.unitIDs[unit] = "stk-web"

	for _, name := range []string{"old", "new"} {
		store.collections[collectionKey("acme", collection.Name(name))] = collection.Name(name)
	}

	store.members[unit] = "old"

	svc, err := collection.NewService(collection.Config{Store: store, Namespaces: nsStore, Now: nil})
	if err != nil {
		t.Fatalf("collection service: %v", err)
	}

	nsSvc, err := namespace.NewService(namespace.Config{Store: nsStore, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	var locks *manuallock.Service
	if lockSvc != nil {
		locks = lockSvc(nsStore)
	}

	entries := newTestAudit()

	handler, err := newCheckedHandler(t, apiinventory.Config{
		AddressGate:   nil,
		Records:       nil,
		Placements:    nil,
		OutputSharing: nil,
		Outputs:       nil,
		Views:         nil,
		Audit:         entries, OnAuditFailure: nil, Locks: locks, PublicURL: "",
		Namespaces:    nsSvc,
		Units:         &memReader{entries: map[namespace.Name][]coreinventory.Entry{}, err: nil},
		Collections:   svc,
		Moves:         moves,
		Deleted:       &memDeleted{entries: nil},
		History:       nil,
		Lifecycles:    testLifecycles(),
		ReadScope:     fixedScope{err: nil, ids: nil, all: true},
		Now:           nil,
		Authenticator: tokenAuthenticator{},
		Authorizer:    authz,
		Sessions:      sessions,
		Logger:        slog.New(slog.DiscardHandler),
		DenialLimiter: nil,
		StateGuard:    stategate.Off("the test keeps no gates"),
	})
	if err != nil {
		t.Fatalf("inventory handler: %v", err)
	}

	return moveFixture{handler: handler, store: store, unitRef: unit, unitText: unit.String(), audit: entries}
}

// move sends the unit move of the fixture to the collection target.
func (f moveFixture) move(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPut,
		"/api/inventory/unit-collection?unit="+f.unitText,
		strings.NewReader(`{"collection":"`+target+`"}`),
	)
	req.Header.Set("Authorization", "token test-token")

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

// TestUnitMoveNeedsTheUnitAndBothCollections proves a move checks the unit
// (unit:move, unit:manage-access), the collection it enters (collection:create-unit,
// collection:manage-access) and the collection it leaves (collection:manage-access). A denied check stops the move, and
// the unit
// keeps its collection (ADR 61, decision 4).
func TestUnitMoveNeedsTheUnitAndBothCollections(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		authz  identity.Authorizer
		want   int
		wantIn string
	}{
		{
			name:   "allowed on every check",
			authz:  selectiveAuthorizer{deny: nil},
			want:   http.StatusOK,
			wantIn: "new",
		},
		{
			name:   "denied create-unit on the target collection",
			authz:  objectDenier{action: identity.ActionCollectionCreateUnit, object: "acme/new"},
			want:   http.StatusForbidden,
			wantIn: "old",
		},
		{
			name:   "denied manage-access on the target collection",
			authz:  objectDenier{action: identity.ActionCollectionManageAccess, object: "acme/new"},
			want:   http.StatusForbidden,
			wantIn: "old",
		},
		{
			name:   "denied manage-access on the collection the unit leaves",
			authz:  objectDenier{action: identity.ActionCollectionManageAccess, object: "acme/old"},
			want:   http.StatusForbidden,
			wantIn: "old",
		},
		{
			name:   "denied manage-access on the unit",
			authz:  objectDenier{action: identity.ActionUnitManageAccess, object: "pulumi:acme/web/prod"},
			want:   http.StatusForbidden,
			wantIn: "old",
		},
		{
			name:   "denied unit:move on the unit",
			authz:  objectDenier{action: identity.ActionUnitMove, object: "pulumi:acme/web/prod"},
			want:   http.StatusForbidden,
			wantIn: "old",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newMoveFixture(t, tc.authz)

			rec := f.move(t, "new")
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}

			got, err := f.store.UnitCollection(t.Context(), f.unitRef, "")
			if err != nil {
				t.Fatalf("UnitCollection: %v", err)
			}

			if got.Name.String() != tc.wantIn {
				t.Errorf("unit is in %q, want %q", got.Name, tc.wantIn)
			}
		})
	}
}

// TestUnitMoveWithoutCollectionChecksOnlyTheTarget proves a unit with no
// collection moves in after the check of the target only: it has no old
// collection to check.
func TestUnitMoveWithoutCollectionChecksOnlyTheTarget(t *testing.T) {
	t.Parallel()

	f := newMoveFixture(t, objectDenier{action: identity.ActionCollectionManageAccess, object: "acme/old"})
	f.store.members = map[collection.UnitRef]collection.Name{}

	rec := f.move(t, "new")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	if !strings.Contains(rec.Body.String(), `"previousCollection":""`) {
		t.Errorf("answer lacks the empty previous collection: %s", rec.Body.String())
	}

	got, err := f.store.UnitCollection(t.Context(), f.unitRef, "")
	if err != nil {
		t.Fatalf("UnitCollection: %v", err)
	}

	if got.Name != "new" {
		t.Errorf("unit is in %q, want %q", got.Name, "new")
	}
}

// allowMoves is a move checker that allows every move. The escalation check
// of a move is tested with the access service, so these tests check the
// handler alone.
type allowMoves struct{}

func (allowMoves) CheckMove(
	_ context.Context, _ identity.Principal, _, target identity.Object,
) (string, error) {
	return "col-" + strings.ToLower(target.CollectionName()), nil
}

// denyMoves refuses every move, as the escalation check does when the caller
// holds less on the unit than the target collection gives.
type denyMoves struct{}

func (denyMoves) CheckMove(
	_ context.Context, _ identity.Principal, unit, _ identity.Object,
) (string, error) {
	return "", fmt.Errorf("move %s: %w", unit.String(), identity.ErrDenied)
}

// TestMoveRefusedByTheEscalationCheckAnswersForbidden checks that a move the
// move checker refuses is not made, and answers 403.
func TestMoveRefusedByTheEscalationCheckAnswersForbidden(t *testing.T) {
	t.Parallel()

	f := newMoveFixtureWith(t, objectDenier{action: "", object: ""}, denyMoves{})
	f.store.members = map[collection.UnitRef]collection.Name{}

	rec := f.move(t, "new")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}

	got, err := f.store.UnitCollection(t.Context(), f.unitRef, "")
	if !errors.Is(err, collection.ErrNoCollection) {
		t.Fatalf("UnitCollection = %q, %v; want no collection: a refused move makes no change", got.Name, err)
	}
}

// missingMoves is a move checker that finds no unit or no collection, with the
// errors of the access service.
type missingMoves struct{ err error }

func (m missingMoves) CheckMove(
	_ context.Context, _ identity.Principal, _, _ identity.Object,
) (string, error) {
	return "", m.err
}

// TestMoveOfMissingObjectAnswersNotFound checks that a move into a collection
// that does not exist, or of a unit that does not exist, answers 404 with the
// code of the missing object, and that a move into a collection that exists
// succeeds.
func TestMoveOfMissingObjectAnswersNotFound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		moves    apiinventory.MoveChecker
		wantCode int
		wantErr  string
	}{
		{
			name: "missing collection",
			moves: missingMoves{err: fmt.Errorf("move into acme/nope: %w: %w: collection does not exist",
				access.ErrNotFound, access.ErrCollectionMissing)},
			wantCode: http.StatusNotFound, wantErr: "collection.not-found",
		},
		{
			name: "missing unit",
			moves: missingMoves{err: fmt.Errorf("move: %w: %w: unit does not exist",
				access.ErrNotFound, access.ErrUnitMissing)},
			wantCode: http.StatusNotFound, wantErr: "unit.not-found",
		},
		{name: "collection that exists", moves: allowMoves{}, wantCode: http.StatusOK, wantErr: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newMoveFixtureWith(t, objectDenier{action: "", object: ""}, tc.moves)

			rec := f.move(t, "new")
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantCode, rec.Body.String())
			}

			if tc.wantErr != "" && !strings.Contains(rec.Body.String(), `"`+tc.wantErr+`"`) {
				t.Errorf("body = %s, want error code %s", rec.Body.String(), tc.wantErr)
			}
		})
	}
}

// TestMoveIntoMissingCollectionIsForbiddenBeforeNotFound checks that a caller
// who may not create units in a collection gets 403 for a move into a name
// that does not exist, so the answer does not tell which names exist.
func TestMoveIntoMissingCollectionIsForbiddenBeforeNotFound(t *testing.T) {
	t.Parallel()

	f := newMoveFixtureWith(t,
		objectDenier{action: identity.ActionCollectionCreateUnit, object: "acme/missing"}, allowMoves{})
	f.store.members = map[collection.UnitRef]collection.Name{}

	rec := f.move(t, "missing")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 before any existence check: %s", rec.Code, rec.Body.String())
	}
}
