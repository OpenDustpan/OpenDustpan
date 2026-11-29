package dustpan

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// stubPrincipals is the principal service of the reader tests.
type stubPrincipals struct {
	p   principal.Principal
	err error
}

func (s stubPrincipals) GetPrincipal(_ context.Context, _ string) (principal.Principal, error) {
	if s.err != nil {
		return principal.Principal{}, s.err
	}

	return s.p, nil
}

// stubAuthz is the authorizer of the reader tests. allow holds the triples
// "subject|action|object" that it permits.
type stubAuthz struct {
	allow map[string]bool
	err   error
}

var errAuthzPort = errors.New("the authorization store is down")

func (a stubAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.err != nil {
		return a.err
	}

	if a.allow[p.Subject+"|"+string(action)+"|"+obj.String()] {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

func (a stubAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

func readerNotification(scope notify.Scope, object string) notify.Notification {
	return notify.Notification{
		ID:         "ntf-1",
		Type:       notify.JobFailed,
		Scope:      scope,
		Object:     object,
		ObjectID:   "u-1",
		Subject:    "alice",
		Agent:      "",
		Severity:   notify.SeverityWarning,
		Summary:    "The apply of network failed.",
		Links:      nil,
		Attributes: nil,
		Recipients: nil,
		DedupeKey:  "job-1/failed",
		At:         time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC),
		Sequence:   0,
	}
}

// denialCapture returns a deny writer that keeps its entries.
func denialCapture(entries *[]audit.Entry) notify.DenialWriter {
	return func(_ context.Context, e audit.Entry) error {
		*entries = append(*entries, e)

		return nil
	}
}

// readerCase is one row of the hostile table of the reader.
type readerCase struct {
	name       string
	id         string
	principals stubPrincipals
	authz      stubAuthz
	n          notify.Notification
	want       bool
	wantErr    error
	wantActor  string
	wantReason string
}

// testPrincipal returns a principal record with every field set, so a case
// changes only what it needs.
func testPrincipal() principal.Principal {
	return principal.Principal{
		CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "",
		DisplayName: "", Kind: principal.Kind(""), Source: principal.Source(""), Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}
}

func readerCases() []readerCase {
	shop := notify.NewNamespaceScope("ns-shop", "shop")
	now := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.DisplayName, alice.Kind, alice.Namespace =
		"prn-alice", "alice", "Alice", principal.KindPerson, "shop"

	disabled := alice
	disabled.DisabledAt = now

	return []readerCase{
		{
			name:       "an unknown principal",
			id:         "prn-gone",
			principals: stubPrincipals{p: testPrincipal(), err: principal.ErrNotFound},
			authz:      stubAuthz{allow: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: nil, wantActor: "prn-gone", wantReason: reasonUnknownPrincipal,
		},
		{
			name:       "a disabled principal",
			id:         "",
			principals: stubPrincipals{p: disabled, err: nil},
			authz:      stubAuthz{allow: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonDisabledPrincipal,
		},
		{
			name:       "an authorizer error",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			authz:      stubAuthz{allow: nil, err: errAuthzPort},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: errAuthzPort, wantActor: "alice", wantReason: reasonAuthorizer,
		},
		{
			name:       "the server scope without server:observe",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			authz:      stubAuthz{allow: nil, err: nil},
			n:          readerNotification(notify.ServerScope(), "notifications:@server"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonNoGrant,
		},
		{
			name:       "a unit of another collection",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{"alice|namespace:read|shop": true},
				err:   nil,
			},
			n:    readerNotification(shop, "opentofu:other/network"),
			want: false, wantErr: nil, wantActor: "alice", wantReason: reasonUnitScope,
		},
		{
			name:       "a notification of a namespace that is gone",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			authz:      stubAuthz{allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil},
			n:          readerNotification(notify.StoredScope("ns-shop-1", ""), "notifications:shop"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonScopeNameGone,
		},
		{
			name:       "a unit notification that the principal can read",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{
					"alice|namespace:read|shop":             true,
					"alice|unit:read|opentofu:shop/network": true,
				},
				err: nil,
			},
			n:    readerNotification(shop, "opentofu:shop/network"),
			want: true, wantErr: nil, wantActor: "", wantReason: "",
		},
	}
}

// TestNewNotifyReader checks the constructor: either argument nil is an
// error, and both set answer a reader.
func TestNewNotifyReader(t *testing.T) {
	t.Parallel()

	if r, err := newNotifyReader(nil, stubAuthz{allow: nil, err: nil}); err == nil || r != nil {
		t.Fatalf("newNotifyReader(nil, authz) = %v (%v), want nil and an error", r, err)
	}

	if r, err := newNotifyReader(&principal.Service{}, nil); err == nil || r != nil {
		t.Fatalf("newNotifyReader(principals, nil) = %v (%v), want nil and an error", r, err)
	}

	if r, err := newNotifyReader(&principal.Service{}, stubAuthz{allow: nil, err: nil}); err != nil || r == nil {
		t.Fatalf("newNotifyReader(principals, authz) = %v (%v), want a reader", r, err)
	}
}

// TestCanReadHostile is the table of hostile cases of the reader: each row
// reaches only the reader, as if every other layer had failed. Each refusal
// writes one denial entry, and the authorizer error writes one too.
func TestCanReadHostile(t *testing.T) {
	t.Parallel()

	cases := readerCases()
	for i := range cases {
		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()
			runHostileCase(t, &cases[i])
		})
	}
}

// canReadID returns the principal ID that a case passes to CanRead.
func canReadID(tc *readerCase) string {
	if tc.id == "" {
		return "prn-alice"
	}

	return tc.id
}

// runHostileCase runs one row of the hostile table.
func runHostileCase(t *testing.T, tc *readerCase) {
	t.Helper()

	var entries []audit.Entry

	r := &notifyReader{principals: tc.principals, authz: tc.authz, denial: denialCapture(&entries)}

	got, err := r.CanRead(t.Context(), canReadID(tc), tc.n)
	if got != tc.want || !errors.Is(err, tc.wantErr) {
		t.Fatalf("CanRead = %t (%v), want %t (%v)", got, err, tc.want, tc.wantErr)
	}

	wantDenials := 1
	if tc.want {
		wantDenials = 0
	}

	if len(entries) != wantDenials {
		t.Fatalf("denial entries = %d, want %d", len(entries), wantDenials)
	}

	if tc.want {
		return
	}

	e := entries[0]
	if e.Subject != tc.wantActor || e.Reason != tc.wantReason ||
		e.Kind != audit.KindSecurity || e.Outcome != audit.OutcomeDenied {
		t.Fatalf("denial entry = %+v, want actor %q and reason %q", e, tc.wantActor, tc.wantReason)
	}
}

// TestCanReadDenialEntry is the denial-entry test of the reader: each row of
// the hostile table writes exactly one audit entry, with the actor and the
// reason. Remove the deny call of a row and this test fails on that row.
func TestCanReadDenialEntry(t *testing.T) {
	t.Parallel()

	cases := readerCases()
	for i := range cases {
		if cases[i].want {
			continue
		}

		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()
			runDenialCase(t, &cases[i])
		})
	}
}

// runDenialCase runs one refusal of the hostile table and checks its one
// denial entry.
func runDenialCase(t *testing.T, tc *readerCase) {
	t.Helper()

	var entries []audit.Entry

	r := &notifyReader{principals: tc.principals, authz: tc.authz, denial: denialCapture(&entries)}

	if _, err := r.CanRead(t.Context(), canReadID(tc), tc.n); err != nil && tc.wantErr == nil {
		t.Fatalf("CanRead = %v, want no error", err)
	}

	if len(entries) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(entries))
	}

	if entries[0].Subject != tc.wantActor || entries[0].Reason != tc.wantReason ||
		entries[0].Action == "" || entries[0].Object == "" {
		t.Fatalf("denial entry = %+v, want the actor, the reason, the action and the object", entries[0])
	}
}

// TestCanReadUsesTheScopeID is the removal test of the reader: a principal of
// the namespace made again with the name of the old ID cannot read the
// notification of the old ID, whose namespace is gone. The reader must use
// the display name of the scope, which is empty for the old row, and never
// the ID as a fallback. Change the reader to build the object with
// `n.Scope.String()` and this test fails: "CanRead = true (nil), want false
// (nil)".
func TestCanReadUsesTheScopeID(t *testing.T) {
	t.Parallel()

	oldID := namespace.ID("ns-shop-1")

	// The namespace made again is named after the old ID. Its service
	// principal holds the read action on an object of that name, so a reader
	// that falls back to the ID string allows the old notification.
	svc := testPrincipal()
	svc.ID, svc.Subject, svc.DisplayName, svc.Kind, svc.Namespace =
		"prn-svc", "system:namespace-service:"+oldID.String(), "service", principal.KindService,
		namespace.Name(oldID.String())
	authz := stubAuthz{
		allow: map[string]bool{svc.Subject + "|namespace:read|" + oldID.String(): true},
		err:   nil,
	}

	n := readerNotification(notify.StoredScope(oldID.String(), ""), "shop")

	var entries []audit.Entry

	r := &notifyReader{principals: stubPrincipals{p: svc, err: nil}, authz: authz, denial: denialCapture(&entries)}

	got, err := r.CanRead(t.Context(), svc.ID, n)
	if err != nil || got {
		t.Fatalf("CanRead = %t (%v), want false (nil)", got, err)
	}

	if len(entries) != 1 || entries[0].Reason != reasonScopeNameGone {
		t.Fatalf("denial entries = %+v, want one entry with the reason %q", entries, reasonScopeNameGone)
	}
}
