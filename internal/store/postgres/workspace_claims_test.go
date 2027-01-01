package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// TestClaimStoreConformance runs the claim conformance suite against
// PostgreSQL: the workspace row lock orders the parallel registrations.
func TestClaimStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	workspacetest.RunClaimStore(t, func(t *testing.T) workspacetest.ClaimBackend {
		t.Helper()

		return claimBackend{Store: open(t, base)}
	})
}

// TestClaimWaitsForTheWorkspaceRowLock takes the row lock of the workspace in
// a second transaction and shows that WithClaims waits for it, and then runs
// when the lock goes. The row lock is what orders two registrations on one
// workspace on this adapter.
func TestClaimWaitsForTheWorkspaceRowLock(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	fence, ws := workspacetest.SeedClaimWorkspace(t, s)

	tx := holdWorkspaceRowLock(t, schemaURL, ws)

	entered := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- s.WithClaims(context.Background(), ws, fence, func(workspace.ClaimTx) error {
			close(entered)

			return nil
		})
	}()

	postgres.WaitUntilBlocked(t, tx, done)

	select {
	case <-entered:
		t.Fatal("WithClaims ran while another transaction held the workspace row lock")
	case err := <-done:
		t.Fatalf("WithClaims returned %v while another transaction held the workspace row lock", err)
	default:
	}

	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("WithClaims after the lock went = %v, want nil", err)
	}
}

// holdWorkspaceRowLock opens a second connection to the schema, takes a row lock
// of the workspace ws in a transaction and returns the transaction. The caller
// ends it. The lock is FOR KEY SHARE, and only FOR UPDATE waits for it. So a
// session that waits for it takes the lock that orders two claims.
func holdWorkspaceRowLock(t *testing.T, schemaURL string, ws workspace.ID) pgx.Tx {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, err = tx.Exec(t.Context(), `SELECT id FROM workspaces WHERE id = $1 FOR KEY SHARE`, ws.String()); err != nil {
		t.Fatalf("lock the workspace row: %v", err)
	}

	return tx
}

// TestRenewStatementHoldsItsRules sends hostile parameters straight to the
// renew statement, below every check of the store, the registry and the
// handler: another principal, another workspace, an unknown claim and a lease
// that ended each match no row and change nothing.
func TestRenewStatementHoldsItsRules(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	fence, ws := workspacetest.SeedClaimWorkspace(t, s)

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: s, Versions: s, Deleted: s, Manual: nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         s, Clock: nil, Now: time.Now, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	claim, err := registry.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, WorkspaceID: ws, Base: "sv-acme", Addresses: []string{"aws_instance.a"}, Replace: false,
		Principal: "ada", JobID: "", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
	}, fence)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	q := db.New(conn)

	ok := db.RenewWorkspaceClaimParams{
		LeaseEndsAtMs: claim.LeaseEndsAt.Add(time.Hour).UnixMilli(), NowMs: claim.StartedAt.UnixMilli(), ID: claim.ID,
		WorkspaceID: ws.String(), Principal: "ada",
	}

	wantRenewalsRefused(t, q, &claim, ok)

	got, err := registry.List(t.Context(), ws)
	if err != nil || len(got) != 1 || !got[0].LeaseEndsAt.Equal(claim.LeaseEndsAt) || !got[0].RenewedAt.IsZero() {
		t.Fatalf("claims after the hostile renewals = %+v, %v, want the claim as registered", got, err)
	}

	if _, renewErr := q.RenewWorkspaceClaim(t.Context(), ok); renewErr != nil {
		t.Fatalf("the statement with the rules met = %v, want a row", renewErr)
	}
}

// TestClaimTableRefusesALeaseThatDisagreesWithItsJob sends rows that break the
// CHECK of the table straight to the database: a claim of a job with a lease,
// and a claim with no job and no lease. A good row of each kind goes in.
func TestClaimTableRefusesALeaseThatDisagreesWithItsJob(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	const insert = `INSERT INTO workspace_claims
(id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
 lease_ends_at_ms, renewed_at_ms, plan_id, strict_case)
VALUES ($1, $2, $3, 'sv-acme', '["a"]', 'ada', $4, '', 'accepted', 1, 0, $5, 0, $6, $7)`

	for i, c := range []struct {
		name   string
		job    string
		plan   string
		strict string
		lease  int64
		ok     bool
	}{
		{"claim of a job with a lease", "job-1", "pln-1", "", 90, false},
		{"claim with no job and no lease", "", "", "", 0, false},
		{"claim of a job", "job-1", "pln-1", "", 0, true},
		{"claim with no job and a lease", "", "", "", 90, true},
		{"claim of a job with no plan and no case", "job-2", "", "", 0, false},
		{"unproven claim of a job", "job-3", "", "data-source-unproven", 0, true},
		{"unproven claim that names a plan", "job-4", "pln-1", "data-source-unproven", 0, true},
		{"data source claim with no plan", "job-5", "", "data-source", 0, false},
		{"claim with an unknown case", "job-6", "pln-1", "other", 0, false},
		{"claim with no job and a plan", "", "pln-1", "", 90, false},
		{"claim with no job and a case", "", "", "data-source-unproven", 90, false},
	} {
		_, execErr := conn.Exec(t.Context(), insert, "clm-"+c.name, ws.String(), i+1, c.job, c.lease, c.plan, c.strict)
		if (execErr == nil) != c.ok {
			t.Errorf("%s: insert = %v, want ok %v", c.name, execErr, c.ok)
		}
	}
}

// TestClaimTableRefusesADamagedRefusal sends refusals whose blocker, address and
// case do not agree straight to the database. A good row of each kind goes in.
func TestClaimTableRefusesADamagedRefusal(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	const insert = `INSERT INTO workspace_claims
(id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
 lease_ends_at_ms, renewed_at_ms, plan_id, blocker_id, overlap_address, refusal_case)
VALUES ($1, $2, $3, 'sv-acme', '["a"]', 'ada', 'job-1', '', $4, 1, 0, 0, 0, 'pln-1', $5, $6, $7)`

	for i, c := range []struct {
		name, state, blocker, address, refusal string
		ok                                     bool
	}{
		{"accepted claim", "accepted", "", "", "", true},
		{"refused for an address", "refused", "clm-0", "a", "", true},
		{"refused for a case", "refused", "clm-0", "", "data-source", true},
		{"refused for nothing", "refused", "clm-0", "", "", false},
		{"refused for an address and a case", "refused", "clm-0", "a", "data-source", false},
		{"refused with no blocker", "refused", "", "", "data-source", false},
		{"refused for an unknown case", "refused", "clm-0", "", "other", false},
		{"accepted with a case", "accepted", "", "", "data-source", false},
	} {
		_, execErr := conn.Exec(
			t.Context(), insert, "clm-"+c.name, ws.String(), i+1, c.state, c.blocker, c.address, c.refusal,
		)
		if (execErr == nil) != c.ok {
			t.Errorf("%s: insert = %v, want ok %v", c.name, execErr, c.ok)
		}
	}
}

// TestDamagedClaimTouchFailsClosed writes touch rows that no port writes
// straight to the database: a touch of every address that names an address,
// a touch with null addresses, and a touch with no address. The read of each
// fails, so a registration on the workspace fails and stores no claim, and
// never reads the damaged row as no touch.
func TestDamagedClaimTouchFailsClosed(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	for _, c := range []struct {
		name      string
		addresses string
		all       bool
	}{
		{"every address with a named address", `["aws_instance.a"]`, true},
		{"null addresses", `null`, false},
		{"no address", `[]`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			wantDamagedTouchRefused(t, base, c.addresses, c.all)
		})
	}
}

// wantDamagedTouchRefused writes one damaged touch row, then registers a
// claim on the workspace and fails the test unless the registration fails
// with ErrClaimRow and stores no claim.
func wantDamagedTouchRefused(t *testing.T, base, addresses string, all bool) {
	t.Helper()

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	fence, ws := workspacetest.SeedClaimWorkspace(t, s)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	const insert = `INSERT INTO workspace_claim_touches
(workspace_id, seq, version_id, addresses, finalized_at_ms, all_addresses) VALUES ($1, 1, 'sv-9', $2, 9, $3)`

	if _, err = conn.Exec(t.Context(), insert, ws.String(), addresses, all); err != nil {
		t.Fatalf("insert the damaged touch: %v", err)
	}

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: s, Versions: s, Deleted: s, Manual: nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         s, Clock: nil, Now: time.Now, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	_, err = registry.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, WorkspaceID: ws, Base: "sv-acme", Addresses: []string{"aws_instance.b"},
		Replace: false, Principal: "ada", JobID: "", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
	}, fence)
	if !errors.Is(err, codec.ErrClaimRow) {
		t.Fatalf("register over a damaged touch = %v, want ErrClaimRow", err)
	}

	if got, listErr := registry.List(t.Context(), ws); listErr != nil || len(got) != 0 {
		t.Fatalf("claims after the refusal = %+v, %v, want none", got, listErr)
	}
}

// TestClaimTouchTableRefusesATouchWithNoFinalizeTime sends touch rows with a
// finalize time of 0 and below straight to the database: the CHECK of the
// table refuses them.
func TestClaimTouchTableRefusesATouchWithNoFinalizeTime(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	const insert = `INSERT INTO workspace_claim_touches
(workspace_id, seq, version_id, addresses, finalized_at_ms, all_addresses)
VALUES ($1, $2, 'sv-9', '["a"]', $3, false)`

	for seq, at := range []int64{0, -1} {
		if _, err = conn.Exec(t.Context(), insert, ws.String(), seq+1, at); err == nil {
			t.Fatalf("the table took a touch with the finalize time %d", at)
		}
	}

	if _, err = conn.Exec(t.Context(), insert, ws.String(), 3, 1); err != nil {
		t.Fatalf("the table refused a touch with the finalize time 1: %v", err)
	}
}

// TestClaimsOnTwoWorkspacesOfOneNamespaceInParallel proves that parallel
// registrations on two workspaces of one namespace all succeed and leave the
// audit chain of the namespace valid: the namespace row lock orders the audit
// appends of both workspaces.
func TestClaimsOnTwoWorkspacesOfOneNamespaceInParallel(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	s := open(t, base)
	fence, first := workspacetest.SeedClaimWorkspace(t, s)
	second := workspace.ID(first.String() + "-2")

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: s, Versions: s, Deleted: s, Manual: nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         s, Clock: nil, Now: time.Now, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	const perWorkspace = 6

	targets := []struct {
		ws   workspace.ID
		base workspace.StateVersionID
	}{{first, "sv-acme"}, {second, "sv-acme-2"}}

	errs := make([]error, perWorkspace*len(targets))
	start := make(chan struct{})

	var wg sync.WaitGroup

	for i := range errs {
		target := targets[i%len(targets)]

		wg.Go(func() {
			<-start

			_, errs[i] = registry.Register(t.Context(), &workspace.RegisterClaimRequest{
				ViaJobToken: false, WorkspaceID: target.ws, Base: target.base,
				Addresses: []string{"aws_instance.n" + strconv.Itoa(i)}, Replace: false, Principal: "ada", JobID: "",
				Trigger: "", Audit: workspacetest.AcceptEntry(fence),
			}, fence)
		})
	}

	close(start)
	wg.Wait()

	for i, regErr := range errs {
		if regErr != nil {
			t.Errorf("registration %d: %v", i, regErr)
		}
	}

	for _, target := range targets {
		got, listErr := registry.List(t.Context(), target.ws)
		if listErr != nil || len(got) != perWorkspace {
			t.Errorf("claims of %s = %d, %v, want %d", target.ws, len(got), listErr, perWorkspace)
		}
	}

	invalid, err := audit.CheckScopes(t.Context(), s, []namespace.Name{fence.Namespace})
	if err != nil || invalid != 0 {
		t.Fatalf("audit chain of the namespace: %d breaks, %v, want none", invalid, err)
	}
}

// wantRenewalsRefused sends hostile parameters to the renew statement, one
// change of ok each, and fails the test for each that does not match no row.
func wantRenewalsRefused(t *testing.T, q *db.Queries, claim *workspace.Claim, ok db.RenewWorkspaceClaimParams) {
	t.Helper()

	for name, mutate := range map[string]func(p *db.RenewWorkspaceClaimParams){
		"another principal": func(p *db.RenewWorkspaceClaimParams) { p.Principal = "bob" },
		"another workspace": func(p *db.RenewWorkspaceClaimParams) { p.WorkspaceID += "-2" },
		"unknown claim":     func(p *db.RenewWorkspaceClaimParams) { p.ID = "clm-unknown" },
		"lease that ended":  func(p *db.RenewWorkspaceClaimParams) { p.NowMs = claim.LeaseEndsAt.UnixMilli() },
	} {
		p := ok
		mutate(&p)

		if _, renewErr := q.RenewWorkspaceClaim(t.Context(), p); !errors.Is(renewErr, pgx.ErrNoRows) &&
			!errors.Is(renewErr, sql.ErrNoRows) {
			t.Errorf("%s: statement = %v, want no rows", name, renewErr)
		}
	}
}

// claimBackend is a store that also creates a job for the claim suite.
type claimBackend struct {
	*postgres.Store
}

func (b claimBackend) CreatePlannedJob(ctx context.Context, j *job.Job, fence namespace.Fence) error {
	_, _, err := b.Jobs().Create(ctx, *j, nil, fence, []audit.Entry{workspacetest.JobEntry(j)})

	return err
}

func TestStrictWaitStore(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0).UTC()
	s, path := openClaimsStoreAt(t, at)
	ws, fence, head := workspacetest.SeedClaimWait(t, claimBackend{Store: s})
	s.Close()
	reopened := openURLAt(t, path, at)
	read := func() ([]workspace.ClaimWait, error) {
		var rows []workspace.ClaimWait
		err := reopened.WithClaims(t.Context(), ws, fence, func(tx workspace.ClaimTx) error {
			var err error
			rows, err = tx.Waits(t.Context())
			return err
		})
		return rows, err
	}
	rows, err := read()
	if err != nil || len(rows) != 2 || rows[0] != head {
		t.Fatalf("reopened FIFO: %v", err)
	}
	execRawSQL(t, path, "UPDATE workspace_claim_waits SET principal = 'canary' WHERE seq = 2")
	if rows, err = read(); !errors.Is(err, workspace.ErrInvalidWait) || len(rows) != 0 {
		t.Fatal("corrupt tail exposed queue")
	}
}

func TestStrictWaitSuppressedInsert(t *testing.T) {
	t.Parallel()

	s, path := openClaimsStoreAt(t, time.Unix(1_800_000_000, 0).UTC())
	execRawSQL(t, path, `CREATE FUNCTION skip_wait() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`)
	execRawSQL(t, path, `CREATE TRIGGER skip_wait BEFORE INSERT ON workspace_claim_waits
		FOR EACH ROW EXECUTE FUNCTION skip_wait()`)
	workspacetest.CheckWaitInsertRollback(t, claimBackend{Store: s})
}

// TestClaimTableRefusesADamagedWholeClaim sends claims of the whole workspace whose
// addresses, base and mark for no state do not agree straight to the database. A
// good row of each kind goes in.
func TestClaimTableRefusesADamagedWholeClaim(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	s := openURL(t, schemaURL)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	})

	const insert = `INSERT INTO workspace_claims
(id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, plan_id,
 strict_case, no_state)
VALUES ($1, $2, $3, $4, $5, '@server', 'job-1', '', 'accepted', 1, 'pln-1', $6, $7)`

	const whole = "whole-workspace"

	for i, c := range []struct {
		name, base, addresses, strict string
		noState, ok                   bool
	}{
		{"whole claim", "sv-acme", "[]", whole, false, true},
		{"whole claim with no state", "", "[]", whole, true, true},
		{"whole claim with an address", "sv-acme", `["a"]`, whole, false, false},
		{"whole claim with no base and no mark", "", "[]", whole, false, false},
		{"whole claim with a base and the mark", "sv-acme", "[]", whole, true, false},
		{"claim with addresses and the mark", "", `["a"]`, "", true, false},
		{"claim with no address and no case", "sv-acme", "[]", "", false, false},
	} {
		_, execErr := conn.Exec(
			t.Context(), insert, "clm-"+c.name, ws.String(), i+1, c.base, c.addresses, c.strict, c.noState,
		)
		if (execErr == nil) != c.ok {
			t.Errorf("%s: insert = %v, want ok %v", c.name, execErr, c.ok)
		}
	}
}
