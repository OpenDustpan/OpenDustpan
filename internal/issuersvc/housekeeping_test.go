package issuersvc_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/issuersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// errGrantStoreDown is the failure of an authorizer that cannot decide.
var errGrantStoreDown = errors.New("grant store down")

// failingAuthorizer cannot decide: each question fails.
type failingAuthorizer struct{}

// Authorize implements identity.Authorizer.
func (failingAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errGrantStoreDown
}

// ListObjects implements identity.Authorizer.
func (failingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// scheduleCase is one hostile setup of the scheduled rotation.
type scheduleCase struct {
	name  string
	authz identity.Authorizer
	// rotates is true when the run may change the keys.
	rotates bool
	// denial is the start of the reason of the one denied entry, or "" when
	// the run writes no denied entry.
	denial string
}

// scheduleService returns a service over the store of h with the Authorizer
// authz and the options opts.
func scheduleService(t *testing.T, h *harness, authz identity.Authorizer, opts ...issuersvc.Option) *issuersvc.Service {
	t.Helper()

	svc, err := issuersvc.NewService(issuersvc.Config{
		Store: h.store.Issuer(), Namespaces: h.store, Sealer: scopedSealer{}, Notifier: h.outbox, Fetcher: nil,
		Authorizer: authz, IssuerBaseURL: issuerHost, PublicURL: "https://api.example.com", Now: h.clock.Now,
		Log: nil,
	}, opts...)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc
}

// issuerEntries returns the entries of the action namespace:manage-issuer
// in the namespace of h, newest first.
func issuerEntries(t *testing.T, h *harness) []audit.Entry {
	t.Helper()

	listing, err := h.store.List(t.Context(), h.ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	out := make([]audit.Entry, 0, len(listing.Entries))

	for i := range listing.Entries {
		if listing.Entries[i].Action == string(identity.ActionNamespaceManageIssuer) {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// TestScheduledRotationAuthorizes proves that the scheduled rotation acts only
// through a stored grant of its housekeeping principal on the namespace. A
// revoked grant, an authorizer that cannot decide and a grant to another
// principal change no key and write one denied entry in the namespace. A
// service with no housekeeping principal changes no key. An allowed run names
// the principal in its entry.
func TestScheduledRotationAuthorizes(t *testing.T) {
	t.Parallel()

	with := func(h *harness) []issuersvc.Option {
		return []issuersvc.Option{issuersvc.WithHousekeeping(rotationPrincipal(), h.store)}
	}
	allowed := grants{rotationSubject: {identity.ActionNamespaceManageIssuer}}

	tests := []struct {
		scheduleCase

		options func(h *harness) []issuersvc.Option
	}{
		{scheduleCase{name: "allowed", authz: allowed, rotates: true, denial: ""}, with},
		{scheduleCase{
			name: "revoked grant", authz: grants{}, rotates: false,
			denial: "denied: housekeeping:issuer-rotation may not namespace:manage-issuer",
		}, with},
		{scheduleCase{
			name: "authorizer fails", authz: failingAuthorizer{}, rotates: false,
			denial: "denied: the authorizer could not decide",
		}, with},
		{scheduleCase{
			name:    "grant to another principal",
			authz:   grants{"housekeeping:token-sweep": {identity.ActionNamespaceManageIssuer}},
			rotates: false, denial: "denied: housekeeping:issuer-rotation may not",
		}, with},
		{
			scheduleCase{name: "no housekeeping principal", authz: allowed, rotates: false, denial: ""},
			func(*harness) []issuersvc.Option { return nil },
		},
		{
			scheduleCase{name: "no audit store", authz: allowed, rotates: false, denial: ""},
			func(*harness) []issuersvc.Option {
				return []issuersvc.Option{issuersvc.WithHousekeeping(rotationPrincipal(), nil)}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.createKeys()
			h.clock.Advance(90 * day)

			before := h.states()
			entries := len(issuerEntries(t, h))

			err := scheduleService(t, h, tc.authz, tc.options(h)...).RotateAll(t.Context())
			if tc.rotates != (err == nil) {
				t.Fatalf("RotateAll = %v, want rotates %v", err, tc.rotates)
			}

			if !tc.rotates && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("RotateAll = %v, want ErrDenied", err)
			}

			after := h.states()
			if tc.rotates == (after[profile.KeyRetired] == before[profile.KeyRetired]) {
				t.Fatalf("states %v after %v, want rotates %v", after, before, tc.rotates)
			}

			added := issuerEntries(t, h)
			added = added[:len(added)-entries]
			checkScheduleEntries(t, tc.scheduleCase, added)
		})
	}
}

func checkScheduleEntries(t *testing.T, tc scheduleCase, added []audit.Entry) {
	t.Helper()

	switch {
	case tc.denial != "":
		if !oneEntry(added, rotationSubject, audit.OutcomeDenied, tc.denial) {
			t.Fatalf("entries = %+v, want one denied entry with reason %q", added, tc.denial)
		}
	case tc.rotates:
		if len(added) == 0 {
			t.Fatal("want the entry of the rotation")
		}

		for i := range added {
			if !oneEntry(added[i:i+1], rotationSubject, audit.OutcomeSuccess, "") {
				t.Fatalf("entry = %+v, want a success entry of %s", added[i], rotationSubject)
			}
		}
	default:
		if len(added) != 0 {
			t.Fatalf("entries = %+v, want none", added)
		}
	}
}

// oneEntry reports whether added holds one entry of a service principal
// with the subject, the outcome and a reason that starts with reason.
func oneEntry(added []audit.Entry, subject string, outcome audit.Outcome, reason string) bool {
	return len(added) == 1 && added[0].Subject == subject && added[0].Outcome == outcome &&
		added[0].PrincipalKind == audit.PrincipalKindService && strings.HasPrefix(added[0].Reason, reason)
}
