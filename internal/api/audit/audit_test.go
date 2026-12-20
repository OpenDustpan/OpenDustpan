package audit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	apitaudit "opendustpan.org/opendustpan/internal/api/audit"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// memNamespaceStore is an in-memory namespace.Store.
type memNamespaceStore struct {
	namespaces map[namespace.Name]namespace.Namespace
}

func (m *memNamespaceStore) CreateNamespace(_ context.Context, ns namespace.Namespace) error {
	if _, ok := m.namespaces[ns.Name]; ok {
		return namespace.ErrAlreadyExists
	}

	m.namespaces[ns.Name] = ns

	return nil
}

func (m *memNamespaceStore) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	ns, ok := m.namespaces[name]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return ns, nil
}

func (m *memNamespaceStore) ListNamespaces(_ context.Context) ([]namespace.Namespace, error) {
	out := make([]namespace.Namespace, 0, len(m.namespaces))
	for _, ns := range m.namespaces {
		out = append(out, ns)
	}

	slices.SortFunc(out, func(a, b namespace.Namespace) int {
		return strings.Compare(a.Name.String(), b.Name.String())
	})

	return out, nil
}

func (m *memNamespaceStore) Ping(_ context.Context) error {
	return nil
}

// memAuditStore is an in-memory audit.Store. It chains appends of one
// namespace exactly as the port requires, so handler tests read realistic
// entries. Failures are injected through err.
type memAuditStore struct {
	entries map[namespace.Name][]audit.Entry
	err     error
	// lists counts the calls of List, so a test proves that a refused
	// request never reached the store.
	lists int
}

var (
	_ audit.Store       = (*memAuditStore)(nil)
	_ audit.EntryReader = (*memAuditStore)(nil)
	_ audit.ServerStore = (*memAuditStore)(nil)
)

func (m *memAuditStore) EntryAt(_ context.Context, ns namespace.Name, seq int64) (audit.Entry, error) {
	if m.err != nil {
		return audit.Entry{}, m.err
	}

	for i := range m.entries[ns] {
		if m.entries[ns][i].Sequence == seq {
			return m.entries[ns][i], nil
		}
	}

	return audit.Entry{}, audit.ErrEntryNotFound
}

func (m *memAuditStore) LastEntry(_ context.Context, ns namespace.Name) (audit.Entry, bool, error) {
	chain := m.entries[ns]
	if len(chain) == 0 {
		return audit.Entry{}, false, m.err
	}

	return chain[len(chain)-1], true, m.err
}

func (m *memAuditStore) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if m.err != nil {
		return audit.Entry{}, m.err
	}

	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}

	if e.Namespace != fence.Namespace {
		return audit.Entry{}, fmt.Errorf("%w: namespace mismatch", audit.ErrInvalidEntry)
	}

	chain := m.entries[e.Namespace]

	var prevHash string

	if len(chain) > 0 {
		prevHash = chain[len(chain)-1].Hash
	}

	e.Sequence = int64(len(chain)) + 1
	e.PrevHash = prevHash
	e.Hash = audit.ComputeHash(e, prevHash)
	m.entries[e.Namespace] = append(chain, e)

	return e, nil
}

func (m *memAuditStore) List(
	_ context.Context, ns namespace.Name, page audit.Page,
) (audit.Listing, error) {
	if m.err != nil {
		return audit.Listing{Entries: nil, More: false}, m.err
	}

	m.lists++

	p, err := page.Normalized()
	if err != nil {
		return audit.Listing{Entries: nil, More: false}, err
	}

	chain := m.entries[ns]
	out := make([]audit.Entry, 0, min(len(chain), p.Size))
	more := false

	if len(chain) == 0 {
		return audit.Listing{Entries: out, More: more}, nil
	}

	for i := range slices.Backward(chain) {
		if p.Before != 0 && chain[i].Sequence >= p.Before {
			continue
		}

		if len(out) == p.Size {
			more = true

			break
		}

		out = append(out, chain[i])
	}

	return audit.Listing{Entries: out, More: more}, nil
}

func (m *memAuditStore) Check(_ context.Context, ns namespace.Name) (audit.CheckResult, error) {
	if m.err != nil {
		return audit.CheckResult{}, m.err
	}

	chain := m.entries[ns]

	var prevHash string

	var wantSeq int64 = 1

	for i := range chain {
		e := &chain[i]
		if e.Sequence != wantSeq || e.PrevHash != prevHash || audit.ComputeHash(*e, e.PrevHash) != e.Hash {
			return audit.CheckResult{
				Checked:     int64(len(chain)),
				BadSequence: e.Sequence,
				Unchained:   0,
				Valid:       false,
			}, nil
		}

		prevHash = e.Hash
		wantSeq++
	}

	return audit.CheckResult{Checked: int64(len(chain)), BadSequence: 0, Unchained: 0, Valid: true}, nil
}

func (m *memAuditStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	return m.Append(ctx, namespace.Fence{Namespace: audit.ServerScope, FailoverVersion: 1}, e)
}

// changeEntrySubject rewrites the subject of one stored entry behind the
// back of the store, so the check test reads a broken chain.
func (m *memAuditStore) changeEntrySubject(ns namespace.Name, seq int64, subject string) {
	for i := range m.entries[ns] {
		if m.entries[ns][i].Sequence == seq {
			m.entries[ns][i].Subject = subject
		}
	}
}

// stubAuthenticator denies every token. Tests that send no token never reach it.
type stubAuthenticator struct{}

func (stubAuthenticator) AuthenticateToken(_ context.Context, _ string) (identity.Principal, error) {
	return identity.Principal{}, identity.ErrUnauthenticated
}

// tokenAuthenticator signs in exactly the test token.
type tokenAuthenticator struct{}

func (tokenAuthenticator) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	if token != "test-token" {
		return identity.Principal{}, identity.ErrUnauthenticated
	}

	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject:        "tester",
		DisplayName:    "Tester",
		Admin:          false,
		TokenID:        "",
		TokenExpiresAt: time.Time{},
		Kind:           "",
		Credential:     "",
		JobID:          "",
	}, nil
}

// stubAuthorizer denies every action.
type stubAuthorizer struct{}

func (stubAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, _ identity.Action, _ identity.Object,
) error {
	return identity.ErrDenied
}

// ListObjects gives an administrator every object and any other principal none.
func (stubAuthorizer) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// selectiveAuthorizer denies exactly the actions in deny and allows the rest.
type selectiveAuthorizer struct {
	deny map[identity.Action]bool
}

func (s selectiveAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	if s.deny[action] {
		return fmt.Errorf("%w: test denies %s", identity.ErrDenied, action)
	}

	return nil
}

// ListObjects gives an administrator every object and any other principal none.
func (selectiveAuthorizer) ListObjects(
	_ context.Context,
	p identity.Principal,
	_ identity.Action,
) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// changeTime is a fixed instant for seeded entries.
func changeTime() time.Time {
	return time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
}

// seedEntry appends one reveal entry with subject to ns.
func seedEntry(t *testing.T, store *memAuditStore, ns namespace.Name, subject string) audit.Entry {
	t.Helper()

	stored, err := store.Append(t.Context(), namespace.Fence{Namespace: ns, FailoverVersion: 1}, audit.Entry{
		At:            changeTime(),
		Namespace:     ns,
		Subject:       subject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        "unit:decrypt",
		Object:        "pulumi:" + ns.String() + "/web/prod",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "pulumi-cli/3.200.0",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindReveal,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "req-" + subject,
		ObjectID:      "id-" + subject,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	})
	if err != nil {
		t.Fatalf("seed audit entry: %v", err)
	}

	return stored
}

// newTestHandler builds a Handler over empty stores that denies every
// action, so behavior tests replace what they need.
func newTestHandler(t *testing.T) *apitaudit.Handler {
	t.Helper()

	nsStore := &memNamespaceStore{namespaces: map[namespace.Name]namespace.Namespace{}}
	entries := &memAuditStore{entries: map[namespace.Name][]audit.Entry{}, err: nil, lists: 0}

	namespaces, err := namespace.NewService(
		namespace.Config{Store: nsStore, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	handler, err := apitaudit.NewHandler(apitaudit.Config{
		AddressGate:    nil,
		OnAuditFailure: nil,
		Namespaces:     namespaces,
		Entries:        entries,
		EntryReader:    entries,
		Authenticator:  stubAuthenticator{},
		Authorizer:     stubAuthorizer{},
		Sessions:       nil,
		Logger:         slog.New(slog.DiscardHandler),
		DenialLimiter:  nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// newEnforcingHandler builds a Handler whose namespace reads succeed, so
// the enforcement tests can tell authorization apart from backend failures.
func newEnforcingHandler(
	t *testing.T, authz identity.Authorizer,
) (*apitaudit.Handler, *memAuditStore) {
	t.Helper()

	return newEnforcingHandlerWithSessions(t, authz, nil)
}

// newEnforcingHandlerWithSessions is newEnforcingHandler with the session
// cookie check sessions; nil takes access tokens only.
func newEnforcingHandlerWithSessions(
	t *testing.T, authz identity.Authorizer, sessions *sessionauth.Checker,
) (*apitaudit.Handler, *memAuditStore) {
	t.Helper()

	entries := &memAuditStore{entries: map[namespace.Name][]audit.Entry{}, err: nil, lists: 0}

	namespaces, err := namespace.NewService(
		namespace.Config{Store: &homedNamespaceStore{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	handler, err := apitaudit.NewHandler(apitaudit.Config{
		AddressGate:    nil,
		OnAuditFailure: nil,
		Namespaces:     namespaces,
		Entries:        entries,
		EntryReader:    entries,
		Authenticator:  tokenAuthenticator{},
		Authorizer:     authz,
		Sessions:       sessions,
		Logger:         slog.New(slog.DiscardHandler),
		DenialLimiter:  nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler, entries
}

// homedNamespaceStore answers every namespace whose primary installation is the test installation, so
// the enforcement tests reach the store instead of failing on the primary installation.
type homedNamespaceStore struct{}

func (homedNamespaceStore) CreateNamespace(_ context.Context, _ namespace.Namespace) error {
	return nil
}

func (homedNamespaceStore) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	var out namespace.Namespace

	out.Name = name
	out.PrimaryInstallation = "test-region"
	out.FailoverVersion = 1

	return out, nil
}

func (homedNamespaceStore) ListNamespaces(_ context.Context) ([]namespace.Namespace, error) {
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           changeTime(),
		Name:                "acme",
		PrimaryInstallation: "test-region",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	return []namespace.Namespace{ns}, nil
}

func (homedNamespaceStore) Ping(_ context.Context) error {
	return nil
}

// authedRequest builds a signed-in GET request for target.
func authedRequest(t *testing.T, target string) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	req.Header.Set("Authorization", "token test-token")

	return req
}

// listEntriesItem is one decoded entry of the entry list test.
type listEntriesItem struct {
	Subject   string `json:"subject"`
	Sequence  int64  `json:"sequence"`
	Kind      string `json:"kind"`
	AtMs      int64  `json:"atMs"`
	SourceIP  string `json:"sourceIP"`
	RequestID string `json:"requestID"`
	ObjectID  string `json:"objectID"`
	Hash      string `json:"hash"`
}

// listEntriesDoc is the decoded entry list of the entry list test.
type listEntriesDoc struct {
	Entries       []listEntriesItem `json:"entries"`
	NextPageToken string            `json:"nextPageToken"`
	PageSize      int               `json:"pageSize"`
}

// TestListEntriesAnswersNewestFirst proves the list answers the entries of
// the namespace newest first with the entry fields in camelCase.
func TestListEntriesAnswersNewestFirst(t *testing.T) {
	t.Parallel()

	handler, entries := newEnforcingHandler(t, selectiveAuthorizer{deny: map[identity.Action]bool{}})

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("parse namespace: %v", err)
	}

	seedEntry(t, entries, ns, "first")
	seedEntry(t, entries, ns, "second")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, authedRequest(t, "/api/audit/entries?organization=acme"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
	}

	var got listEntriesDoc

	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}

	checkEntriesNewestFirst(t, got)
	checkListedFirstEntry(t, got.Entries[1])
}

// checkEntriesNewestFirst fails the test unless got holds two entries,
// newest first.
func checkEntriesNewestFirst(t *testing.T, got listEntriesDoc) {
	t.Helper()

	if len(got.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(got.Entries))
	}

	if got.Entries[0].Subject != "second" || got.Entries[1].Subject != "first" {
		t.Fatalf("order = %q, %q, want second then first", got.Entries[0].Subject, got.Entries[1].Subject)
	}
}

// checkListedFirstEntry fails the test unless first carries the sequence,
// kind, time, source, request, object ID and hash of a stored entry.
func checkListedFirstEntry(t *testing.T, first listEntriesItem) {
	t.Helper()

	if first.Sequence != 1 || first.Kind != "reveal" || first.AtMs == 0 ||
		first.SourceIP == "" || first.RequestID == "" || first.ObjectID != "id-first" || first.Hash == "" {
		t.Fatalf("entry = %+v, want sequence, kind, time, source, request, object ID and hash", first)
	}
}

// TestListEntriesAnswers404ForAnUnknownNamespaceFirst proves the list of a
// namespace that does not exist answers 404 before the page values are read:
// the page size and the token of the request are not valid on purpose.
func TestListEntriesAnswers404ForAnUnknownNamespaceFirst(t *testing.T) {
	t.Parallel()

	nsStore := &memNamespaceStore{namespaces: map[namespace.Name]namespace.Namespace{}}
	entries := &memAuditStore{entries: map[namespace.Name][]audit.Entry{}, err: nil, lists: 0}

	namespaces, err := namespace.NewService(
		namespace.Config{Store: nsStore, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	handler, err := apitaudit.NewHandler(apitaudit.Config{
		AddressGate:    nil,
		OnAuditFailure: nil,
		Namespaces:     namespaces,
		Entries:        entries,
		EntryReader:    entries,
		Authenticator:  tokenAuthenticator{},
		Sessions:       nil,
		Authorizer:     selectiveAuthorizer{deny: map[identity.Action]bool{}},
		Logger:         slog.New(slog.DiscardHandler),
		DenialLimiter:  nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, authedRequest(t, "/api/audit/entries?organization=ghost&pageSize=0&pageToken=%25%25"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

// TestCheckChainAnswersValid proves the check answers a valid chain.
func TestCheckChainAnswersValid(t *testing.T) {
	t.Parallel()

	handler, entries := newEnforcingHandler(t, selectiveAuthorizer{deny: map[identity.Action]bool{}})

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("parse namespace: %v", err)
	}

	seedEntry(t, entries, ns, "first")
	seedEntry(t, entries, ns, "second")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, authedRequest(t, "/api/audit/check?organization=acme"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
	}

	var got struct {
		Valid          bool  `json:"valid"`
		EntriesChecked int64 `json:"entriesChecked"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}

	if !got.Valid || got.EntriesChecked != 2 {
		t.Fatalf("check = %+v, want valid with 2 entries", got)
	}
}

// TestCheckChainFindsAChangedEntry proves the check answers the sequence of
// the changed entry.
func TestCheckChainFindsAChangedEntry(t *testing.T) {
	t.Parallel()

	handler, entries := newEnforcingHandler(t, selectiveAuthorizer{deny: map[identity.Action]bool{}})

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("parse namespace: %v", err)
	}

	seedEntry(t, entries, ns, "first")
	seedEntry(t, entries, ns, "second")
	entries.changeEntrySubject(ns, 1, "mallory")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, authedRequest(t, "/api/audit/check?organization=acme"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
	}

	var got struct {
		Valid       bool  `json:"valid"`
		BadSequence int64 `json:"badSequence"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}

	if got.Valid || got.BadSequence != 1 {
		t.Fatalf("check = %+v, want invalid with bad sequence 1", got)
	}
}

// SetOverrides is not used by this fake.
func (*memNamespaceStore) SetOverrides(context.Context, namespace.Name, namespace.Overrides, namespace.Fence) error {
	return nil
}

// SetOverrides is not used by this fake.
func (homedNamespaceStore) SetOverrides(context.Context, namespace.Name, namespace.Overrides, namespace.Fence) error {
	return nil
}

func TestMergedAuditEntry(t *testing.T) {
	t.Parallel()
	h, store := newEnforcingHandler(t, selectiveAuthorizer{deny: map[identity.Action]bool{}})
	seedEntry(t, store, "acme", "other")
	var e audit.Entry
	e.Subject = "tester"
	e.At = changeTime()
	e.Namespace = "acme"
	e.Kind = audit.KindChange
	e.Channel = audit.ChannelAPI
	e.Outcome = audit.OutcomeSuccess
	e.Action = string(identity.ActionUnitWrite)
	e.Object = "opentofu:acme/web"
	e.Reason = "merged"
	e.Changes = []audit.Change{{Key: "claimID", New: "claim-a", Old: nil, Layer: "", TakesEffect: ""}}
	if _, err := store.Append(t.Context(), namespace.Fence{Namespace: "acme", FailoverVersion: 1}, e); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"claim-a": 1, "claim-b": 0} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authedRequest(t, "/api/audit/entries?organization=acme&claimID="+id))
		var got listEntriesDoc
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got.Entries) != want {
			t.Fatalf("claim %s: %d entries, status %d, error %v", id, len(got.Entries), rec.Code, err)
		}
	}
}

func TestMergedAuditRequiresNamespaceReadAudit(t *testing.T) {
	t.Parallel()
	h, _ := newEnforcingHandler(
		t,
		selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionNamespaceReadAudit: true}},
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, authedRequest(t, "/api/audit/entries?organization=acme&claimID=clm-a"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

// TestClaimIDQueryHostile sends each hostile claimID value straight to the
// entries route. Each answers 400 request.invalid-query. The cases fail when
// the check of the claimID value is removed.
func TestClaimIDQueryHostile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "repeated claimID", query: "claimID=clm-a&claimID=clm-a"},
		{name: "129 characters", query: "claimID=" + strings.Repeat("a", 129)},
		{name: "NUL byte", query: "claimID=clm-a%00"},
		{name: "path traversal", query: "claimID=../x"},
		{name: "empty value", query: "claimID="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h, store := newEnforcingHandler(t, selectiveAuthorizer{deny: map[identity.Action]bool{}})
			seedEntry(t, store, "acme", "other")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, authedRequest(t, "/api/audit/entries?organization=acme&"+tc.query))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "request.invalid-query") {
				t.Fatalf("answer = %d %s, want 400 request.invalid-query", rec.Code, rec.Body)
			}
		})
	}
}
