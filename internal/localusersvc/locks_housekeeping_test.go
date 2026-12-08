package localusersvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// pruneSubject is the subject of the principal of the purpose name-lock-prune.
const pruneSubject = "housekeeping:name-lock-prune"

// pruner returns the principal of the purpose name-lock-prune.
func pruner() identity.Principal {
	return principalOf("name-lock-prune")
}

// principalOf returns the principal of the housekeeping purpose name.
func principalOf(name string) identity.Principal {
	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		panic("no housekeeping purpose " + name)
	}

	return principal.Housekeeping(purpose)
}

// callerWith returns a principal with the subject and no other field.
func callerWith(subject string) identity.Principal {
	return identity.Principal{
		Subject: subject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

// allowAll is an authorizer that allows each action. Tests that do not test
// the authorization use it.
type allowAll struct{}

func (allowAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// denyAll is an authorizer that refuses each action, as a revoked grant does.
type denyAll struct{}

func (denyAll) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	return &identity.DeniedError{Subject: p.Subject, Action: a, Object: o}
}

// brokenAuthorizer is an authorizer that cannot decide.
type brokenAuthorizer struct{}

func (brokenAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errDiskOnFire
}

// recordAudit keeps the entries that a run appends, or fails with err.
type recordAudit struct {
	err     error
	entries []audit.Entry
}

func newRecordAudit(err error) *recordAudit {
	return &recordAudit{err: err, entries: nil}
}

func (r *recordAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if r.err != nil {
		return audit.Entry{}, r.err
	}

	r.entries = append(r.entries, e)

	return e, nil
}

// emptyBatches returns a counter that deletes nothing and counts its calls.
func emptyBatches() *batchPrune {
	return &batchPrune{NameLockCounter: nil, after: nil, calls: 0, batches: nil}
}

// runPrune runs the prune as the principal of its purpose with an authorizer
// that allows it.
func runPrune(
	ctx context.Context, locks authgate.NameLockCounter, clock localusersvc.PruneClock,
) (localusersvc.PruneResult, error) {
	return localusersvc.PruneLocks(ctx, localusersvc.PruneConfig{
		Principal: pruner(), Authorizer: allowAll{}, Audit: newRecordAudit(nil), Locks: locks, Clock: clock,
	})
}

// realAuthorizer returns the authorizer of the stored grants of the fixture.
func (f *fixture) realAuthorizer(t *testing.T) *access.Authorizer {
	t.Helper()

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: f.store, Callers: f.store, Collections: nil, Units: f.store, Principals: f.store,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	return authz
}

// prune runs the prune as the principal of its purpose, decided by the stored
// grants of the fixture, and appends its refusals to the store.
func (f *fixture) prune(
	ctx context.Context, locks authgate.NameLockCounter, clock localusersvc.PruneClock,
) (localusersvc.PruneResult, error) {
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: f.store, Callers: f.store, Collections: nil, Units: f.store, Principals: f.store,
	})
	if err != nil {
		return localusersvc.PruneResult{}, err
	}

	return localusersvc.PruneLocks(ctx, localusersvc.PruneConfig{
		Principal: pruner(), Authorizer: authz, Audit: f.store, Locks: locks, Clock: clock,
	})
}

// TestPruneIsAttributed proves that the entry of a run of the prune names the
// principal of its purpose and never the server, and that the stored grant of
// the principal lets the run pass.
func TestPruneIsAttributed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	if _, err := f.prune(t.Context(), f.store, newFakePruneClock().clock()); err != nil {
		t.Fatalf("prune: %v", err)
	}

	entries := f.entriesWith(t, localusersvc.ActionNameLocksPruned)
	if len(entries) != 1 {
		t.Fatalf("entries of the prune = %d, want 1", len(entries))
	}

	if entries[0].Subject != pruneSubject || entries[0].Subject == history.ServerSubject ||
		entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry of the prune = %+v, want the subject %q and the outcome success", entries[0], pruneSubject)
	}
}

// TestPruneRunsWithTheStoredGrant proves the pass case of the denial table:
// with the stored grant of its purpose, the run does its batch and writes no
// refusal. A prune that refuses each run fails this test.
func TestPruneRunsWithTheStoredGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	rec := newRecordAudit(nil)
	batches := emptyBatches()

	_, err := localusersvc.PruneLocks(t.Context(), localusersvc.PruneConfig{
		Principal: pruner(), Authorizer: f.realAuthorizer(t), Audit: rec, Locks: batches,
		Clock: newFakePruneClock().clock(),
	})
	if err != nil || batches.calls != 1 || len(rec.entries) != 0 {
		t.Fatalf("prune = %v after %d batches with %d refusals, want one batch and no refusal",
			err, batches.calls, len(rec.entries))
	}
}

// TestRevokeStopsThePrune proves that a prune with no grant, with the grant
// of another purpose, with a refusing authorizer and with an authorizer that
// cannot decide changes nothing: no batch runs, and one denied entry names
// the principal and the action. A prune that skips the check fails each case.
func TestRevokeStopsThePrune(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		caller       identity.Principal
		storedGrants bool
		authz        localusersvc.Authorizer
		wantDenied   bool
	}{
		{
			name: "no grant at all", caller: callerWith("housekeeping:nobody"), storedGrants: true, authz: nil,
			wantDenied: true,
		},
		{
			name: "the grant of another purpose", caller: principalOf("token-sweep"), storedGrants: true, authz: nil,
			wantDenied: true,
		},
		{name: "a refusing authorizer", caller: pruner(), storedGrants: false, authz: denyAll{}, wantDenied: true},
		{
			name: "an authorizer that cannot decide", caller: pruner(), storedGrants: false, authz: brokenAuthorizer{},
			wantDenied: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := newRecordAudit(nil)
			batches := emptyBatches()

			authz := tc.authz
			if tc.storedGrants {
				authz = newFixture(t).realAuthorizer(t)
			}

			res, err := localusersvc.PruneLocks(t.Context(), localusersvc.PruneConfig{
				Principal: tc.caller, Authorizer: authz, Audit: rec, Locks: batches, Clock: newFakePruneClock().clock(),
			})
			if err == nil || batches.calls != 0 || res.Batches != 0 || res.StopReason != localusersvc.PruneStopDenied {
				t.Fatalf("prune = %+v, %v after %d batches, want an error and no batch", res, err, batches.calls)
			}

			if errors.Is(err, identity.ErrDenied) != tc.wantDenied {
				t.Fatalf("prune = %v, want a denial: %v", err, tc.wantDenied)
			}

			// An authorizer that cannot decide is a denial, and the refusal keeps
			// its answer.
			if _, broken := tc.authz.(brokenAuthorizer); broken && !errors.Is(err, errDiskOnFire) {
				t.Fatalf("prune = %v, want the answer of the authorizer", err)
			}

			checkDeniedPrune(t, rec, tc.caller.Subject)
		})
	}
}

// checkDeniedPrune checks that rec holds one denied entry that names subject
// and the action of the prune.
func checkDeniedPrune(t *testing.T, rec *recordAudit, subject string) {
	t.Helper()

	if len(rec.entries) != 1 {
		t.Fatalf("entries of a refused prune = %d, want 1", len(rec.entries))
	}

	e := rec.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Subject == history.ServerSubject ||
		e.Action != localusersvc.ActionNameLocksPruned || e.Namespace != audit.ServerScope {
		t.Fatalf("entry of a refused prune = %+v, want the outcome denied and the subject %q", e, subject)
	}

	found := false

	for _, c := range e.Changes {
		if c.Key == "action" && c.New == string(identity.ActionServerPruneNameLocks) {
			found = true
		}
	}

	if !found {
		t.Fatalf("changes of a refused prune = %+v, want the action %s", e.Changes, identity.ActionServerPruneNameLocks)
	}
}

// TestPruneRefusalNeedsItsRecord proves that a refusal whose entry cannot be
// appended still stops the run and returns both errors.
func TestPruneRefusalNeedsItsRecord(t *testing.T) {
	t.Parallel()

	batches := emptyBatches()

	_, err := localusersvc.PruneLocks(t.Context(), localusersvc.PruneConfig{
		Principal: pruner(), Authorizer: denyAll{}, Audit: newRecordAudit(errDiskOnFire), Locks: batches,
		Clock: newFakePruneClock().clock(),
	})
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errDiskOnFire) || batches.calls != 0 {
		t.Fatalf("prune = %v after %d batches, want the denial and the audit error, and no batch", err, batches.calls)
	}
}

// TestPruneNeedsItsPrincipalAndPorts proves that a run with no principal, no
// authorizer or no audit port fails closed before any batch.
func TestPruneNeedsItsPrincipalAndPorts(t *testing.T) {
	t.Parallel()

	cases := map[string]func(c *localusersvc.PruneConfig){
		"no principal":  func(c *localusersvc.PruneConfig) { c.Principal = callerWith("") },
		"no authorizer": func(c *localusersvc.PruneConfig) { c.Authorizer = nil },
		"no audit":      func(c *localusersvc.PruneConfig) { c.Audit = nil },
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			batches := emptyBatches()
			cfg := localusersvc.PruneConfig{
				Principal: pruner(), Authorizer: allowAll{}, Audit: newRecordAudit(nil), Locks: batches,
				Clock: newFakePruneClock().clock(),
			}
			mutate(&cfg)

			_, err := localusersvc.PruneLocks(t.Context(), cfg)
			if !errors.Is(err, localusersvc.ErrMissingDependency) || batches.calls != 0 {
				t.Fatalf("prune = %v after %d batches, want ErrMissingDependency and no batch", err, batches.calls)
			}
		})
	}
}
