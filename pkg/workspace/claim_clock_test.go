package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errClockDown is the failure of a clock that cannot be read.
var errClockDown = errors.New("the clock of the database is down")

// claimClock is the clock of a database.
type claimClock struct {
	err error
	at  time.Time
}

// DatabaseNow implements blob.DatabaseClock.
func (c *claimClock) DatabaseNow(context.Context) (time.Time, error) {
	return c.at, c.err
}

// skewedRegistry returns a registry whose instance clock is one hour behind the clock of
// the database.
func skewedRegistry(t *testing.T, f *claimFixture, clock *claimClock) *workspace.ClaimRegistry {
	t.Helper()

	slow := clock.at.Add(-time.Hour)
	f.store = workspace.NewMemoryClaimStore(f.workspaces)

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.workspaces, Versions: f.versions, Deleted: f.deleted, Manual: nil,
		Plans: claimplantest.Managed, CheckApplyJob: nil, Store: f.store, Clock: clock,
		Now: func() time.Time { return slow }, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	return r
}

// wrapperRequest returns a claim of the local wrapper, which has a lease.
func wrapperRequest(f *claimFixture) *workspace.RegisterClaimRequest {
	return &workspace.RegisterClaimRequest{
		WorkspaceID: f.ws, Base: f.base, Addresses: []string{"null_resource.a"},
		Principal: "ada", JobID: "", Trigger: "", Replace: false, ViaJobToken: false, Audit: claimAudit(),
	}
}

// TestClaimLeaseUsesTheClockOfTheDatabase proves that the start, the renewal and the end
// of a lease all come from the clock of the database, also when the clock of the
// instance is one hour behind.
func TestClaimLeaseUsesTheClockOfTheDatabase(t *testing.T) {
	t.Parallel()

	var person identity.Principal

	person.Subject = "ada"

	f := newClaimFixture()
	clock := &claimClock{err: nil, at: time.UnixMilli(1_700_000_000_000).UTC()}
	r := skewedRegistry(t, f, clock)

	claim, err := r.Register(t.Context(), wrapperRequest(f), f.fence)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	if want := clock.at.Add(workspace.ClaimLease); !claim.StartedAt.Equal(clock.at) || !claim.LeaseEndsAt.Equal(want) {
		t.Fatalf("lease = %v to %v, want %v to %v", claim.StartedAt, claim.LeaseEndsAt, clock.at, want)
	}

	clock.at = clock.at.Add(workspace.ClaimLease / 2)

	claim, err = r.Renew(t.Context(), f.ws, claim.ID, &person, f.fence)
	if want := clock.at.Add(workspace.ClaimLease); err != nil || !claim.LeaseEndsAt.Equal(want) {
		t.Fatalf("renew = lease to %v, %v; want %v", claim.LeaseEndsAt, err, want)
	}

	clock.at = claim.LeaseEndsAt.Add(time.Second)

	if _, err = r.Renew(t.Context(), f.ws, claim.ID, &person, f.fence); !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("renew after the lease = %v, want ErrClaimEnded", err)
	}

	if n, err := r.ExpireLeases(t.Context(), f.fence, 10); err != nil || n != 1 {
		t.Fatalf("expire = %d, %v; want one claim", n, err)
	}
}

// TestClaimClockFailsClosed proves that no call takes the clock of the instance when the
// clock of the database cannot be read, and that nothing is stored.
func TestClaimClockFailsClosed(t *testing.T) {
	t.Parallel()

	var person identity.Principal

	person.Subject = "ada"

	f := newClaimFixture()
	clock := &claimClock{err: nil, at: time.UnixMilli(1_700_000_000_000).UTC()}
	r := skewedRegistry(t, f, clock)

	claim, err := r.Register(t.Context(), wrapperRequest(f), f.fence)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	clock.err = errClockDown

	for name, call := range map[string]func(ctx context.Context, fence namespace.Fence) error{
		"register": func(ctx context.Context, fence namespace.Fence) error {
			_, callErr := r.Register(ctx, wrapperRequest(f), fence)

			return callErr
		},
		"renew": func(ctx context.Context, fence namespace.Fence) error {
			_, callErr := r.Renew(ctx, f.ws, claim.ID, &person, fence)

			return callErr
		},
		"expire": func(ctx context.Context, fence namespace.Fence) error {
			_, callErr := r.ExpireLeases(ctx, fence, 10)

			return callErr
		},
		"apply": func(ctx context.Context, _ namespace.Fence) error {
			return r.ApplyClaim(ctx, f.ws, "job-1", "plan-1")
		},
	} {
		if callErr := call(t.Context(), f.fence); !errors.Is(callErr, errClockDown) {
			t.Errorf("%s = %v, want the error of the clock", name, callErr)
		}
	}

	claims, err := r.List(t.Context(), f.ws)
	if err != nil || len(claims) != 1 || !claims[0].LeaseEndsAt.Equal(claim.LeaseEndsAt) {
		t.Fatalf("claims = %+v, %v; want the first one with no change", claims, err)
	}
}

// TestClaimRegistryNeedsAClock proves that a registry with no clock is an error, and that
// it never takes the clock of the instance on its own.
func TestClaimRegistryNeedsAClock(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()

	_, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: f.workspaces, Versions: f.versions, Deleted: f.deleted, Manual: nil,
		Plans: claimplantest.Managed, CheckApplyJob: nil, Store: f.store, Clock: nil, Now: nil, Lease: 0,
	})
	if !errors.Is(err, workspace.ErrMissingDependency) {
		t.Fatalf("NewClaimRegistry = %v, want ErrMissingDependency", err)
	}
}

// timedClaims lets a service see an independent database clock.
type timedClaims struct {
	workspace.ClaimStore
	*claimClock
}

// TestReadStateForClaimUsesDatabaseTime supplies a job claim with a lease,
// as a damaged row might. A job normally has no lease. Only the database
// clock can say whether the lease on this row has ended.
func TestReadStateForClaimUsesDatabaseTime(t *testing.T) {
	t.Parallel()
	clock := &claimClock{err: nil, at: time.Time{}}
	var deadline time.Time
	f := newFixtureClaims(t, mergeFixtureDeps(t), func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
		rows := &hostileClaimStore{MemoryClaimStore: inner, list: func(claims []workspace.Claim) []workspace.Claim {
			for i := range claims {
				claims[i].LeaseEndsAt = deadline
			}
			return claims
		}}
		return timedClaims{ClaimStore: rows, claimClock: clock}
	})
	base := claimedFixture(t, f)
	read := func() (workspace.StateVersion, error) {
		return f.svc.ReadStateForClaim(t.Context(), f.ws.ID, "job-a")
	}

	deadline = f.now.Add(-time.Hour)
	clock.at = deadline.Add(-time.Millisecond)
	if got, err := read(); err != nil || got.ID != base.ID {
		t.Errorf("fast instance read = %s, %v, want %s", got.ID, err, base.ID)
	}
	deadline = f.now.Add(time.Hour)
	clock.at = deadline
	if _, err := read(); !errors.Is(err, workspace.ErrClaimEnded) {
		t.Errorf("slow instance read at expiry = %v, want ErrClaimEnded", err)
	}
	clock.err = errClockDown
	if _, err := read(); !errors.Is(err, errClockDown) {
		t.Errorf("clock failure = %v, want clock error", err)
	}
}

// TestMergeChecksWrapperLeaseOnDatabaseTime uses a real wrapper claim.
// The instance still sees the lease as live when the database reaches its end.
func TestMergeChecksWrapperLeaseOnDatabaseTime(t *testing.T) {
	t.Parallel()
	clock := &claimClock{err: nil, at: time.Time{}}
	f := newFixtureClaims(t, mergeFixtureDeps(t), func(inner *workspace.MemoryClaimStore) workspace.ClaimStore {
		return timedClaims{ClaimStore: inner, claimClock: clock}
	})
	base := claimedFixture(t, f)
	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock before wrapper: %v", err)
	}
	registerWrapperClaim(t.Context(), t, f, base.ID)
	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock for merge: %v", err)
	}
	upload := func() error {
		pending := declareJobA(t, f, 2, mergeRequest)
		_, err := f.svc.MergeStateUpload(
			t.Context(),
			pending.Version.ID,
			pending.Upload,
			strings.NewReader(mergeRequest),
		)
		return err
	}
	clock.at = f.now.Add(workspace.ClaimLease - time.Millisecond)
	if err := upload(); !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("merge with live wrapper = %v, want ErrWholeUnitLocked", err)
	}
	clock.err = errClockDown
	if err := upload(); !errors.Is(err, errClockDown) {
		t.Fatalf("merge with no clock = %v, want clock error", err)
	}
	clock.err = nil
	clock.at = f.now.Add(workspace.ClaimLease)
	if err := upload(); err != nil {
		t.Fatalf("merge at lease expiry: %v", err)
	}
}
