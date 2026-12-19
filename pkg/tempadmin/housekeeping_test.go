package tempadmin_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// errAuthorizerDown is the failure of an authorizer that cannot decide.
var errAuthorizerDown = errors.New("authorizer down")

// expiryAuthorizer answers err for the expiry action of the housekeeping
// principal on the installation, and denies each other question.
type expiryAuthorizer struct{ err error }

// Authorize implements identity.Authorizer.
func (a expiryAuthorizer) Authorize(
	_ context.Context,
	p identity.Principal,
	act identity.Action,
	o identity.Object,
) error {
	if p.Subject != expirySubject || act != identity.ActionServerExpireTemporaryAdministrators ||
		o != identity.ServerObject() {
		return identity.ErrDenied
	}

	return a.err
}

// ListObjects implements identity.Authorizer.
func (expiryAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// expiryCase is one hostile input to the scheduled expiry or to the expiry at
// a use.
type expiryCase struct {
	name string
	// subject is the subject of the principal of the case, and authz its
	// authorizer.
	subject string
	authz   identity.Authorizer
	ended   bool
	// denial is the start of the reason of the one denied entry, or "" when
	// the case writes no denied entry.
	denial string
}

func expiryCases() []expiryCase {
	return []expiryCase{
		{name: "allowed", subject: expirySubject, authz: expiryAuthorizer{err: nil}, ended: true, denial: ""},
		{
			name:    "revoked grant",
			subject: expirySubject, authz: expiryAuthorizer{err: identity.ErrDenied},
			ended:  false,
			denial: "denied: housekeeping:temp-admin-expiry may not server:expire-temporary-administrators",
		},
		{
			name: "authorizer fails", subject: expirySubject, authz: expiryAuthorizer{err: errAuthorizerDown},
			ended: false, denial: "denied: the authorizer could not decide",
		},
		{
			name: "another principal", subject: "housekeeping:token-sweep", authz: expiryAuthorizer{err: nil},
			ended: false, denial: "denied: housekeeping:token-sweep may not",
		},
		{
			name:    "no authorizer",
			subject: expirySubject, authz: nil,
			ended: false, denial: "",
		},
		{
			name:    "no principal",
			subject: "", authz: expiryAuthorizer{err: nil},
			ended: false, denial: "",
		},
	}
}

// newExpiredRecord makes alice a temporary administrator in a new store and
// answers the store and the record.
func newExpiredRecord(t *testing.T) (*fakeStore, tempadmin.TempAdmin) {
	t.Helper()

	store := newFakeStore()

	rec, err := testService(store).Create(t.Context(), callerEntry(), tempadmin.Input{
		Subject: "alice", PrincipalID: "prn-alice", CreatedBy: "host", Reason: testReason,
	})
	if err != nil {
		t.Fatalf("create temporary administrator: %v", err)
	}

	return store, rec
}

// checkExpiryOutcome checks the record of alice and the entries that the
// housekeeper and the store wrote.
func checkExpiryOutcome(t *testing.T, tc expiryCase, store *fakeStore, audits *fakeAudit) {
	t.Helper()

	if store.disabled["prn-alice"] != tc.ended || store.records["prn-alice"].EndedAt.IsZero() == tc.ended {
		t.Fatalf("record ended = %v, want %v", store.disabled["prn-alice"], tc.ended)
	}

	if tc.ended && !oneEntry(store.entries[len(store.entries)-1:], expirySubject, audit.OutcomeSuccess, "") {
		t.Fatalf("expiry entries = %+v, want a success entry of %s", store.entries, expirySubject)
	}

	checkDenials(t, tc, audits)
}

// checkDenials checks the denied entries that the housekeeper wrote.
func checkDenials(t *testing.T, tc expiryCase, audits *fakeAudit) {
	t.Helper()

	var denied []audit.Entry

	for i := range audits.entries {
		if audits.entries[i].Outcome == audit.OutcomeDenied {
			denied = append(denied, audits.entries[i])
		}
	}

	if tc.denial == "" {
		if len(denied) != 0 {
			t.Fatalf("denied entries = %+v, want none", denied)
		}

		return
	}

	if len(denied) != 1 || !oneEntry(denied, denied[0].Subject, audit.OutcomeDenied, tc.denial) ||
		denied[0].Action != string(identity.ActionServerExpireTemporaryAdministrators) {
		t.Fatalf("denied entries = %+v, want one with reason %q", denied, tc.denial)
	}
}

// TestScheduledExpiryAuthorizes proves that the scheduled expiry acts only
// through a stored grant of its housekeeping principal. A denial, an
// authorizer that cannot decide, another principal and an incomplete
// housekeeper end no record; a denial writes one denied entry.
func TestScheduledExpiryAuthorizes(t *testing.T) {
	t.Parallel()

	for _, tc := range expiryCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, rec := newExpiredRecord(t)
			audits := newFakeAudit()
			at := rec.ExpiresAt.Add(time.Minute)

			svc := testServiceAt(store, at)

			done, err := svc.SweepScheduled(t.Context(), principalOf(tc.subject), tc.authz, audits)
			if tc.ended != (err == nil) || (len(done) == 1) != tc.ended {
				t.Fatalf("sweep = %v, %v; want ended %v", done, err, tc.ended)
			}

			if !tc.ended && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("sweep error = %v, want ErrDenied", err)
			}

			checkExpiryOutcome(t, tc, store, audits)
		})
	}
}

// TestScheduledExpiryNeedsAuditStore proves that a scheduled expiry with no
// audit store for its denial ends no record.
func TestScheduledExpiryNeedsAuditStore(t *testing.T) {
	t.Parallel()

	store, rec := newExpiredRecord(t)
	svc := testServiceAt(store, rec.ExpiresAt.Add(time.Minute))

	done, err := svc.SweepScheduled(t.Context(), testExpiryPrincipal(), expiryAuthorizer{err: nil}, nil)
	if !errors.Is(err, identity.ErrDenied) || len(done) != 0 || store.disabled["prn-alice"] {
		t.Fatalf("sweep = %v, %v; want a refusal that ends nothing", done, err)
	}
}

// principalOf returns the housekeeping principal of the expiry with the
// subject subject.
func principalOf(subject string) identity.Principal {
	p := testExpiryPrincipal()
	p.Subject = subject

	return p
}

// TestSweepNeedsSubject proves that a sweep entry with no subject ends no
// record: no sweep falls back to a subject of the server.
func TestSweepNeedsSubject(t *testing.T) {
	t.Parallel()

	store, rec := newExpiredRecord(t)
	e := callerEntry()
	e.Subject = ""

	done, err := testServiceAt(store, rec.ExpiresAt.Add(time.Minute)).Sweep(t.Context(), e)
	if !errors.Is(err, tempadmin.ErrMissingDependency) || len(done) != 0 || store.disabled["prn-alice"] {
		t.Fatalf("sweep = %v, %v; want ErrMissingDependency and no expiry", done, err)
	}
}

// TestExpiryAtUseAuthorizes proves that the expiry at the first use after
// the end of a record acts only through a stored grant of the housekeeping
// principal. The use is refused in each case.
func TestExpiryAtUseAuthorizes(t *testing.T) {
	t.Parallel()

	for _, tc := range expiryCases() {
		if tc.denial == "" && !tc.ended {
			// NewDecorator refuses an incomplete housekeeper: see
			// TestDecoratorNeedsExpiry.
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, rec := newExpiredRecord(t)
			audits := newFakeAudit()

			dec, err := tempadmin.NewDecorator(tempadmin.DecoratorConfig{
				Next: fakeAuthn{principal: identity.Principal{
					Subject: "alice", DisplayName: "alice", Admin: false, TokenID: "tok-alice",
					TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
					Kind: "", Credential: "", JobID: "",
				}},
				Records: store, Principals: store, Request: nil, Expirer: store, Audit: audits,
				ExpiryPrincipal: principalOf(tc.subject), ExpiryAuthorizer: tc.authz,
				Now: func() time.Time { return rec.ExpiresAt }, Logger: nil,
			})
			if err != nil {
				t.Fatalf("new decorator: %v", err)
			}

			if _, err := dec.AuthenticateToken(t.Context(), "good"); !errors.Is(err, identity.ErrUnauthenticated) {
				t.Fatalf("use after the expiry = %v, want ErrUnauthenticated", err)
			}

			checkExpiryOutcome(t, tc, store, audits)
		})
	}
}

// TestDecoratorNeedsExpiry proves that NewDecorator refuses a config with no
// expiry principal or no expiry authorizer.
func TestDecoratorNeedsExpiry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		subject string
		authz   identity.Authorizer
	}{
		{name: "no principal", subject: "", authz: allowExpiry{}},
		{name: "no authorizer", subject: expirySubject, authz: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newFakeStore()

			_, err := tempadmin.NewDecorator(tempadmin.DecoratorConfig{
				Next:    fakeAuthn{principal: testExpiryPrincipal()},
				Records: store, Principals: store, Request: nil, Expirer: store, Audit: newFakeAudit(),
				ExpiryPrincipal: principalOf(tc.subject), ExpiryAuthorizer: tc.authz, Now: nil, Logger: nil,
			})
			if !errors.Is(err, tempadmin.ErrMissingDependency) {
				t.Fatalf("new decorator = %v, want ErrMissingDependency", err)
			}
		})
	}
}

// oneEntry reports whether added holds one entry of a service principal
// with the subject, the outcome and a reason that starts with reason.
func oneEntry(added []audit.Entry, subject string, outcome audit.Outcome, reason string) bool {
	return len(added) == 1 && added[0].Subject == subject && added[0].Outcome == outcome &&
		added[0].PrincipalKind == audit.PrincipalKindService && strings.HasPrefix(added[0].Reason, reason)
}
