package changeorders_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const basePath = "/api/dustpan/v1/namespaces/acme/change-orders"

// fakeNamespaces answers the namespaces acme and other.
type fakeNamespaces struct{}

func (fakeNamespaces) CreateNamespace(context.Context, namespace.Namespace) error { return nil }

func (fakeNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	if name != "acme" && name != "other" {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.Unix(0, 0), Name: name, PrimaryInstallation: "test-region",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}, nil
}

func (fakeNamespaces) SetOverrides(context.Context, namespace.Name, namespace.Overrides, namespace.Fence) error {
	return nil
}

func (fakeNamespaces) ListNamespaces(context.Context) ([]namespace.Namespace, error) { return nil, nil }

func (fakeNamespaces) Ping(context.Context) error { return nil }

// fakeUnits holds the workspaces ws-0 to ws-99 of acme and ws-x of other.
type fakeUnits struct{}

func (fakeUnits) GetUnit(_ context.Context, unitID string) (coreinventory.Entry, error) {
	ns, name := namespace.Name("acme"), strings.Replace(unitID, "ws-", "net-", 1)

	switch {
	case unitID == "ws-x":
		ns, name = "other", "db"
	case !slices.Contains(unitIDs(100), unitID):
		return coreinventory.Entry{}, coreinventory.ErrUnitNotFound
	default:
		// A workspace of acme.
	}

	return coreinventory.Entry{
		LastRelease: nil, ManualLock: nil, LastChanged: time.Unix(0, 0), Namespace: ns, Tool: "opentofu",
		Name: name, UnitID: unitID, DisplayName: "", Status: "", ResourceCount: nil, Lock: nil, Collection: "",
		Labels: nil,
	}, nil
}

// unitIDs returns the IDs ws-0 to ws-(n-1).
func unitIDs(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("ws-%d", i)
	}

	return out
}

// unitRef returns the unit reference of the workspace with the ID id of acme.
func unitRef(id string) string {
	return "opentofu:acme/" + strings.Replace(id, "ws-", "net-", 1)
}

// memStore is a change order store in memory that stores the answer of an
// Idempotency-Key in its write, as the SQL stores do.
type memStore struct {
	mu      sync.Mutex
	orders  map[changeorder.ID]changeorder.Order
	ids     []changeorder.ID
	entries []audit.Entry
	records *idempotencytest.Memory
}

func (s *memStore) CreateChangeOrder(
	ctx context.Context, o changeorder.Order, w changeorder.Fenced,
) (changeorder.Order, error) {
	if err := changeorder.CheckWrite(o.Namespace(), w); err != nil {
		return changeorder.Order{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.finish(ctx, o); err != nil {
		return changeorder.Order{}, err
	}

	s.orders[o.ID()] = o
	s.ids = append(s.ids, o.ID())
	s.entries = append(s.entries, w.Entries...)

	return o, nil
}

func (s *memStore) GetChangeOrder(_ context.Context, id changeorder.ID) (changeorder.Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	o, ok := s.orders[id]
	if !ok {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	return o, nil
}

func (s *memStore) ListChangeOrders(_ context.Context, q changeorder.Filter) (changeorder.Page, error) {
	if _, err := q.Check(); err != nil {
		return changeorder.Page{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	page := changeorder.Page{Orders: nil, NextPageToken: ""}

	for _, id := range s.ids {
		o := s.orders[id]
		if o.Namespace() == q.Namespace && (q.Unit == "" || slices.ContainsFunc(o.Current().Units(),
			func(u identity.Object) bool { return u.UnitID() == q.Unit })) {
			page.Orders = append(page.Orders, o)
		}
	}

	return page, nil
}

func (s *memStore) CloseChangeOrder(
	ctx context.Context, id changeorder.ID, c changeorder.Closure, version int64, w changeorder.Fenced,
) (changeorder.Order, error) {
	if err := changeorder.CheckWrite(w.Fence.Namespace, w); err != nil {
		return changeorder.Order{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	o, ok := s.orders[id]
	if !ok {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	if o.Version() != version {
		return changeorder.Order{}, changeorder.ErrConflict
	}

	next, err := o.Close(c)
	if err != nil {
		return changeorder.Order{}, err
	}

	if err := s.finish(ctx, next); err != nil {
		return changeorder.Order{}, err
	}

	s.orders[id] = next
	s.entries = append(s.entries, w.Entries...)

	return next, nil
}

func (s *memStore) ExpireChangeOrder(
	context.Context, changeorder.ID, time.Time, changeorder.Fenced,
) (changeorder.Order, error) {
	return changeorder.Order{}, changeorder.ErrTransition
}

func (s *memStore) finish(ctx context.Context, o changeorder.Order) error {
	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return nil
	}

	return c.Finish(o, func(token string, a idempotency.Answer) error {
		return s.records.Complete(ctx, c.Ref, token, a)
	})
}

func (s *memStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.orders)
}

// fakePeople holds the stored principals of the tests.
type fakePeople struct{}

func (fakePeople) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	var kind principal.Kind

	switch subject {
	case "alice", "bob", "carol":
		kind = principal.KindPerson
	case "agent":
		kind = principal.KindAgent
	default:
		return principal.Principal{}, principal.ErrNotFound
	}

	return principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), DisabledAt: time.Time{}, ID: "prn-" + subject,
		Subject: subject, DisplayName: subject, Kind: kind, Source: "", Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}, nil
}

// tokenAuthenticator signs in the principal of the token "tok-<subject>".
type tokenAuthenticator struct{}

func (tokenAuthenticator) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	subject, ok := strings.CutPrefix(token, "tok-")
	if !ok || subject == "" {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	kind := identity.KindPerson
	if subject == "agent" {
		kind = identity.KindAgent
	}

	return identity.Principal{
		Subject: subject, DisplayName: subject, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: kind, Credential: "", JobID: "",
	}, nil
}

// offsiteSubject is the subject whose client address is outside the IP
// allowlist of each namespace: the authorizer refuses each check for it as
// the allowlist gate does.
const offsiteSubject = "offsite"

// grantAuthorizer allows "<action> <object>" for a subject, and the action on
// each unit of a namespace that a grant on the namespace names.
type grantAuthorizer struct {
	mu    sync.Mutex
	holds map[string]map[string]bool
}

func newAuthorizer() *grantAuthorizer {
	return &grantAuthorizer{mu: sync.Mutex{}, holds: map[string]map[string]bool{}}
}

func (a *grantAuthorizer) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if p.Subject == offsiteSubject {
		return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	h := a.holds[p.Subject]
	if h[string(action)+" "+obj.String()] || h[string(action)+" "+obj.Namespace().String()] {
		return nil
	}

	return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

func (a *grantAuthorizer) ListObjects(
	_ context.Context, p identity.Principal, action identity.Action,
) (identity.Scope, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	s := identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}

	for hold := range a.holds[p.Subject] {
		act, ref, _ := strings.Cut(hold, " ")
		if act != string(action) {
			continue
		}

		if obj, err := identity.ParseObject(ref); err == nil {
			if obj.IsUnit() {
				s.Units = append(s.Units, obj)
			} else {
				s.Namespaces = append(s.Namespaces, obj)
			}
		}
	}

	return s, nil
}

func (a *grantAuthorizer) grant(subject string, holds ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.holds[subject] == nil {
		a.holds[subject] = map[string]bool{}
	}

	for _, h := range holds {
		a.holds[subject][h] = true
	}
}

// everything returns the holds of a person with each action on acme.
func everything() []string {
	return []string{
		string(identity.ActionNamespaceRead) + " acme",
		string(identity.ActionChangeOrderRead) + " acme",
		string(identity.ActionChangeOrderAuthor) + " acme",
	}
}

// recordingAudit keeps each entry.
type recordingAudit struct {
	audit.Store

	mu      sync.Mutex
	entries []audit.Entry
}

func (a *recordingAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, e)

	return e, nil
}

func (a *recordingAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, e)

	return e, nil
}

func (a *recordingAudit) denials() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		if a.entries[i].Outcome == audit.OutcomeDenied {
			out = append(out, a.entries[i])
		}
	}

	return out
}

// spyService counts the calls of the routes into the service.
type spyService struct {
	changeorders.Service

	mu    sync.Mutex
	calls int
}

func (s *spyService) Create(
	ctx context.Context, p identity.Principal, ns namespace.Name, in changeordersvc.CreateInput,
) (changeorder.Order, error) {
	s.count()

	return s.Service.Create(ctx, p, ns, in)
}

func (s *spyService) Get(
	ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID,
) (changeorder.Order, error) {
	s.count()

	return s.Service.Get(ctx, p, ns, id)
}

func (s *spyService) List(
	ctx context.Context, p identity.Principal, q changeorder.Filter,
) (changeordersvc.ListResult, error) {
	s.count()

	return s.Service.List(ctx, p, q)
}

func (s *spyService) Close(
	ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID, in changeordersvc.CloseInput,
) (changeorder.Order, error) {
	s.count()

	return s.Service.Close(ctx, p, ns, id, in)
}

func (s *spyService) count() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls++
}

func (s *spyService) seen() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.calls
}

// rig holds the handler and the fakes behind it.
type rig struct {
	handler http.Handler
	served  http.Handler
	authz   *grantAuthorizer
	store   *memStore
	audit   *recordingAudit
	service *spyService
}

func newRig(t *testing.T) *rig {
	t.Helper()

	return newRigWithGate(t, nil)
}

// addressChecker is the address gate of the handler, as route.AddressChecker.
type addressChecker interface {
	CheckAddress(ctx context.Context, name namespace.Name) error
}

// switchGate is a policy-free address gate. It allows every address until
// refuse is set, and then refuses every address.
type switchGate struct {
	mu     sync.Mutex
	refuse bool
	asked  int
}

func (g *switchGate) CheckAddress(context.Context, namespace.Name) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.asked++
	if g.refuse {
		return errors.Join(identity.ErrDenied, ipallow.ErrAddressNotAllowed)
	}

	return nil
}

func (g *switchGate) refuseAll() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.refuse = true
}

// newRigWithGate is newRig with gate as the address gate of the handler.
// A nil gate gives the handler no address gate.
func newRigWithGate(t *testing.T, gate addressChecker) *rig {
	t.Helper()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	logger := slog.New(slog.DiscardHandler)
	records := idempotencytest.NewMemory()
	store := &memStore{
		mu: sync.Mutex{}, orders: map[changeorder.ID]changeorder.Order{}, ids: nil, entries: nil, records: records,
	}
	authz := newAuthorizer()
	auditStore := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

	recorder, err := changeorders.NewRecorder(authz, auditStore, namespaces, logger, nil)
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}

	svc, err := changeordersvc.NewService(changeordersvc.Config{
		Store: store, Namespaces: namespaces, Units: fakeUnits{}, People: fakePeople{}, Authorizer: authz,
		Denials: changeorders.Denials{Recorder: recorder}, Now: nil, Logger: logger,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	spy := &spyService{Service: svc, mu: sync.Mutex{}, calls: 0}

	idem, err := idempotent.New(idempotent.Config{Store: records, Logger: logger, Now: nil, MaxBodyBytes: 64 << 10})
	if err != nil {
		t.Fatalf("idempotency: %v", err)
	}

	handler, err := changeorders.NewHandler(changeorders.Config{
		Namespaces: namespaces, Units: fakeUnits{}, Orders: store, Service: spy, Idempotency: idem,
		Authenticator: tokenAuthenticator{}, Authorizer: authz, Audit: auditStore, OnAuditFailure: nil,
		DenialLimiter: nil, Sessions: nil, Logger: logger, AddressGate: nil,
	})
	if gate != nil {
		handler, err = changeorders.NewHandler(changeorders.Config{
			Namespaces: namespaces, Units: fakeUnits{}, Orders: store, Service: spy, Idempotency: idem,
			Authenticator: tokenAuthenticator{}, Authorizer: authz, Audit: auditStore, OnAuditFailure: nil,
			DenialLimiter: nil, Sessions: nil, Logger: logger, AddressGate: gate,
		})
	}
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return &rig{
		handler: handler,
		served:  apidesctest.CheckStatus(t, handler),
		authz:   authz,
		store:   store,
		audit:   auditStore,
		service: spy,
	}
}

// request is one call of a test.
type request struct {
	method, path, token, body string
	headers                   map[string]string
}

func (r *rig) serve(t *testing.T, q request) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), q.method, q.path, strings.NewReader(q.body))
	if q.token != "" {
		req.Header.Set("Authorization", "token "+q.token)
	}

	for k, v := range q.headers {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	r.served.ServeHTTP(rec, req)

	return rec
}

// createBody returns the body of a create of the units.
func createBody(t *testing.T, units ...string) string {
	t.Helper()

	data, err := json.Marshal(map[string]any{
		"title": "Rotate keys", "description": "Rotate the keys.", "units": units,
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	return string(data)
}

// create creates a change order of the units as alice.
func (r *rig) create(t *testing.T, units ...string) orderDoc {
	t.Helper()

	r.authz.grant("alice", everything()...)

	rec := r.serve(t, request{
		method: http.MethodPost, path: basePath, token: "tok-alice", body: createBody(t, units...), headers: nil,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}

	return decodeOrder(t, rec)
}

// orderDoc is the part of the answer of a change order that the tests read.
type orderDoc struct {
	ID                 string      `json:"id"`
	State              string      `json:"state"`
	Version            int64       `json:"version"`
	IdleTimeoutSeconds int64       `json:"idleTimeoutSeconds"`
	ExpiresAt          string      `json:"expiresAt"`
	UpdatedAt          string      `json:"updatedAt"`
	Revision           revisionDoc `json:"revision"`
}

// revisionDoc is the revision of an answer.
type revisionDoc struct {
	Number int       `json:"number"`
	Units  []unitDoc `json:"units"`
}

// unitDoc is one unit of a revision of an answer.
type unitDoc struct {
	UnitID string `json:"unitID"`
	Tool   string `json:"tool"`
}

func decodeOrder(t *testing.T, rec *httptest.ResponseRecorder) orderDoc {
	t.Helper()

	var d orderDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}

	return d
}

// errorDoc is an error answer.
type errorDoc struct {
	Code      int    `json:"code"`
	Message   string `json:"message"`
	ErrorCode string `json:"errorCode"`
}
