package maintenance_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// errUndecided is the answer of an authorizer that cannot decide.
var errUndecided = errors.New("the grant store is not available")

// undecidedAuthorizer answers every check with an error that is not a denial,
// as an authorizer whose grant store fails.
type undecidedAuthorizer struct{}

func (undecidedAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errUndecided
}

func (undecidedAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, errUndecided
}

// housekeepingSubject returns the subject of the housekeeping principal of
// the purpose name.
func housekeepingSubject(t *testing.T, name string) identity.Principal {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose named %q", name)
	}

	return principal.Housekeeping(purpose)
}

// sweepGrantCase is one hostile case of the service layer: the grants that
// the authorizer holds, and whether the run may act.
type sweepGrantCase struct {
	name    string
	authz   func(t *testing.T, self identity.Principal, action identity.Action) identity.Authorizer
	allowed bool
}

// sweepGrantCases returns the cases that each housekeeping service must pass
// alone: no grant, the grant of another purpose, the action of another
// purpose, an authorizer that cannot decide, and the grant of the purpose.
func sweepGrantCases() []sweepGrantCase {
	return []sweepGrantCase{
		{
			name: "no grant",
			authz: func(*testing.T, identity.Principal, identity.Action) identity.Authorizer {
				return housekeepingtest.NewGrants()
			},
			allowed: false,
		},
		{
			name: "grant of another purpose",
			authz: func(t *testing.T, _ identity.Principal, action identity.Action) identity.Authorizer {
				t.Helper()

				return housekeepingtest.Allowing(housekeepingSubject(t, "artifact-sweep").Subject, action)
			},
			allowed: false,
		},
		{
			name: "grant of the server subject",
			authz: func(_ *testing.T, _ identity.Principal, action identity.Action) identity.Authorizer {
				return housekeepingtest.Allowing(string(audit.ServerScope), action)
			},
			allowed: false,
		},
		{
			name: "grant of another action",
			authz: func(_ *testing.T, self identity.Principal, _ identity.Action) identity.Authorizer {
				return housekeepingtest.Allowing(self.Subject, identity.ActionServerSweepArtifacts)
			},
			allowed: false,
		},
		{
			name: "authorizer cannot decide",
			authz: func(*testing.T, identity.Principal, identity.Action) identity.Authorizer {
				return undecidedAuthorizer{}
			},
			allowed: false,
		},
		{
			name: "grant of the purpose",
			authz: func(_ *testing.T, self identity.Principal, action identity.Action) identity.Authorizer {
				return housekeepingtest.Allowing(self.Subject, action)
			},
			allowed: true,
		},
	}
}

// openSweepStore opens a real store with the namespace acme.
func openSweepStore(t *testing.T) (*sqlite.Store, *namespace.Service) {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: testRegion})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	if _, createErr := namespaces.Create(t.Context(), testNamespace); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	return st, namespaces
}

// checkDenialEntry fails t unless log holds exactly one entry with the
// outcome denied, and it names self and not the server.
func checkDenialEntry(t *testing.T, entries []audit.Entry, self identity.Principal) {
	t.Helper()

	denials := 0

	for i := range entries {
		e := &entries[i]

		if e.Subject == string(audit.ServerScope) {
			t.Fatalf("audit entry %+v names the server", e)
		}

		if e.Outcome != audit.OutcomeDenied {
			continue
		}

		denials++

		if e.Subject != self.Subject {
			t.Fatalf("denial subject = %q, want %q", e.Subject, self.Subject)
		}
	}

	if denials != 1 {
		t.Fatalf("denial entries = %d, want 1", denials)
	}
}

// TestSweepPrincipalCheckpointSweep is the hostile table of the service layer
// for the sweep of superseded checkpoint blobs. Each case sends its grants
// straight to the service, on a real store, as if the authorizer had no other
// layer. Only the grant of the purpose lets the sweep run; every other case
// changes nothing, returns an error and writes one denial that names the
// principal of the sweep.
func TestSweepPrincipalCheckpointSweep(t *testing.T) {
	t.Parallel()

	for _, tc := range sweepGrantCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkCheckpointSweep(t, tc)
		})
	}
}

// newSweepUpdates returns the update service of a real store whose checkpoint
// sweep acts as self, asks authz and writes its denials to log.
func newSweepUpdates(
	t *testing.T, self identity.Principal, authz identity.Authorizer, log *housekeepingtest.AuditLog,
) *stack.Updates {
	t.Helper()

	st, namespaces := openSweepStore(t)

	stacks, err := stack.NewService(
		stack.Config{
			Store:       st,
			Namespaces:  namespaces,
			Now:         nil,
			State:       nil,
			Retention:   0,
			ManualLocks: nil,
			JobWrites:   nil,
		},
	)
	if err != nil {
		t.Fatalf("stack service: %v", err)
	}

	updates, err := stack.NewUpdates(stack.UpdatesConfig{
		SupersededGrace: nil,
		CheckpointSweep: stack.SweepAccess{Principal: self, Authorizer: authz, Audit: log},
		Membership:      stacktest.PlacedAll(), Sealer: secrettest.NewMemorySealer(),
		BlobGuard:   blobguardtest.None{},
		ManualLocks: nil,
		JobWrites:   nil, Updates: st, Tokens: nil, Checkpoints: st, Events: st, Namespaces: namespaces,
		Stacks: stacks, Blobs: newTestBlobs(t), Now: nil, Logger: nil, MaxCheckpointBytes: 0, Journal: nil,
		Replayer: nil, Refusals: stacktest.NewRefusals(), OnDeleteWait: nil,
	})
	if err != nil {
		t.Fatalf("update service: %v", err)
	}

	return updates
}

// checkCheckpointSweep runs one case of TestSweepPrincipalCheckpointSweep.
func checkCheckpointSweep(t *testing.T, tc sweepGrantCase) {
	t.Helper()

	self := stacktest.CheckpointSweepPrincipal(t)
	log := housekeepingtest.NewAuditLog()
	updates := newSweepUpdates(t, self, tc.authz(t, self, identity.ActionServerSweepCheckpoints), log)

	_, err := updates.SweepSuperseded(t.Context())

	if tc.allowed {
		if err != nil {
			t.Fatalf("sweep with the grant of the purpose: %v", err)
		}

		if n := len(log.Entries()); n != 0 {
			t.Fatalf("audit entries = %d after an allowed sweep, want 0", n)
		}

		return
	}

	if err == nil {
		t.Fatal("sweep without the grant of the purpose: err = nil, want a refusal")
	}

	checkDenialEntry(t, log.Entries(), self)
}

// TestSweepPrincipalNameLockPrune is the hostile table of the service layer
// for the prune of the name counts, on a real store. Only the grant of the
// purpose lets the prune run, and each entry of the run names its principal.
// Every other case prunes nothing and writes one denial that names the
// principal.
func TestSweepPrincipalNameLockPrune(t *testing.T) {
	t.Parallel()

	for _, tc := range sweepGrantCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkNameLockPrune(t, tc)
		})
	}
}

// checkNameLockPrune runs one case of TestSweepPrincipalNameLockPrune.
func checkNameLockPrune(t *testing.T, tc sweepGrantCase) {
	t.Helper()

	st, _ := openSweepStore(t)
	self := housekeepingSubject(t, "name-lock-prune")
	log := housekeepingtest.NewAuditLog()

	res, err := localusersvc.PruneLocks(t.Context(), localusersvc.PruneConfig{
		Principal: self, Authorizer: tc.authz(t, self, identity.ActionServerPruneNameLocks), Audit: log,
		Locks: st, Clock: localusersvc.NewPruneClock(time.Now),
	})

	if tc.allowed {
		if err != nil {
			t.Fatalf("prune with the grant of the purpose: %v", err)
		}

		last, found, readErr := st.LastEntry(t.Context(), audit.ServerScope)
		if readErr != nil || !found {
			t.Fatalf("read the newest server entry: %v, found %t", readErr, found)
		}

		if last.Subject != self.Subject {
			t.Fatalf("batch entry subject = %q, want %q", last.Subject, self.Subject)
		}

		return
	}

	if err == nil || res.StopReason != localusersvc.PruneStopDenied || res.Deleted != 0 {
		t.Fatalf("prune without the grant = %+v, %v; want a denied run that deletes nothing", res, err)
	}

	checkDenialEntry(t, log.Entries(), self)
}
