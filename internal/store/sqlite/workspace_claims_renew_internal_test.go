package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// fixedRenewer is a layer below the store that returns one row for each
// renewal, as a statement that failed to hold its rules would.
type fixedRenewer struct {
	row db.RenewWorkspaceClaimRow
}

func (f fixedRenewer) RenewWorkspaceClaim(
	context.Context, db.RenewWorkspaceClaimParams,
) (db.RenewWorkspaceClaimRow, error) {
	return f.row, nil
}

// renewRow returns the row of claim clm-1 of workspace ws-1 for ada, a wrapper
// claim with a lease.
func renewRow() db.RenewWorkspaceClaimRow {
	return db.RenewWorkspaceClaimRow{
		ID: "clm-1", WorkspaceID: "ws-1", Base: "sv-1", Addresses: `["a"]`, Principal: "ada", JobID: "",
		TriggerName: "", State: "accepted", StartedAtMs: 1_700_000_000_000, EndedAtMs: 0,
		LeaseEndsAtMs: 1_700_000_090_000, RenewedAtMs: 1_700_000_000_000,
		BlockerID: "", OverlapAddress: "", LastClientSerial: -1, StrictCase: "", RefusalCase: "", PlanID: "",
		NoState: 0,
	}
}

// TestRenewClaimRowRefusesForeignRows sends the row of another principal, of a
// job claim with no lease, of another workspace and of another claim to the
// store layer straight, through a layer below that returns them.
func TestRenewClaimRowRefusesForeignRows(t *testing.T) {
	t.Parallel()

	renewal := workspace.ClaimRenewal{
		Workspace: "ws-1", ClaimID: "clm-1", Principal: "ada", Now: time.UnixMilli(1_700_000_000_000).UTC(),
		Lease: workspace.ClaimLease,
	}

	if _, err := renewClaimRow(t.Context(), fixedRenewer{row: renewRow()}, renewal); err != nil {
		t.Fatalf("the row of the principal = %v, want nil", err)
	}

	for name, mutate := range map[string]func(r *db.RenewWorkspaceClaimRow){
		"another principal": func(r *db.RenewWorkspaceClaimRow) { r.Principal = "bob" },
		"claim of a job": func(r *db.RenewWorkspaceClaimRow) {
			r.JobID, r.PlanID, r.LeaseEndsAtMs, r.RenewedAtMs = "job-1", "pln-1", 0, 0
		},
		"another workspace": func(r *db.RenewWorkspaceClaimRow) { r.WorkspaceID = "ws-2" },
		"another claim":     func(r *db.RenewWorkspaceClaimRow) { r.ID = "clm-2" },
	} {
		row := renewRow()
		mutate(&row)

		_, err := renewClaimRow(t.Context(), fixedRenewer{row: row}, renewal)
		if !errors.Is(err, workspace.ErrClaimNotFound) {
			t.Errorf("%s: renewClaimRow = %v, want ErrClaimNotFound", name, err)
		}
	}
}

// TestRenewStatementHoldsItsRules sends hostile parameters straight to the
// renew statement, below every check of the store, the registry and the
// handler: another principal, another workspace, an unknown claim and a lease
// that ended each match no row and change nothing.
func TestRenewStatementHoldsItsRules(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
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

	entry := manualEntry(fence, manuallock.NamespaceTarget(fence.Namespace))
	entry.Action = string(identity.ActionUnitClaimRegister)

	claim, err := registry.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: false, WorkspaceID: ws, Base: "sv-acme", Addresses: []string{"aws_instance.a"}, Replace: false,
		Principal: "ada", JobID: "", Trigger: "", Audit: entry,
	}, fence)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	ok := db.RenewWorkspaceClaimParams{
		LeaseEndsAtMs: claim.LeaseEndsAt.Add(time.Hour).UnixMilli(), NowMs: claim.StartedAt.UnixMilli(), ID: claim.ID,
		WorkspaceID: ws.String(), Principal: "ada",
	}

	for name, mutate := range map[string]func(p *db.RenewWorkspaceClaimParams){
		"another principal": func(p *db.RenewWorkspaceClaimParams) { p.Principal = "bob" },
		"another workspace": func(p *db.RenewWorkspaceClaimParams) { p.WorkspaceID = ws.String() + "-2" },
		"unknown claim":     func(p *db.RenewWorkspaceClaimParams) { p.ID = "clm-unknown" },
		"lease that ended":  func(p *db.RenewWorkspaceClaimParams) { p.NowMs = claim.LeaseEndsAt.UnixMilli() },
	} {
		p := ok
		mutate(&p)

		if _, renewErr := s.queries.RenewWorkspaceClaim(t.Context(), p); !errors.Is(renewErr, sql.ErrNoRows) {
			t.Errorf("%s: statement = %v, want no rows", name, renewErr)
		}
	}

	got, err := registry.List(t.Context(), ws)
	if err != nil || len(got) != 1 || !got[0].LeaseEndsAt.Equal(claim.LeaseEndsAt) || !got[0].RenewedAt.IsZero() {
		t.Fatalf("claims after the hostile renewals = %+v, %v, want the claim as registered", got, err)
	}

	if _, renewErr := s.queries.RenewWorkspaceClaim(t.Context(), ok); renewErr != nil {
		t.Fatalf("the statement with the rules met = %v, want a row", renewErr)
	}
}

// TestClaimTableRefusesALeaseThatDisagreesWithItsJob sends rows that break the
// CHECK of the table straight to the database: a claim of a job with a lease,
// and a claim with no job and no lease. A good row of each kind goes in.
func TestClaimTableRefusesALeaseThatDisagreesWithItsJob(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	const insert = `INSERT INTO workspace_claims
(id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
 lease_ends_at_ms, renewed_at_ms, plan_id, strict_case)
VALUES (?, ?, ?, 'sv-acme', '["a"]', 'ada', ?, '', 'accepted', 1, 0, ?, 0, ?, ?)`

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
		_, err := s.conn.ExecContext(
			t.Context(),
			insert,
			"clm-"+c.name,
			ws.String(),
			i+1,
			c.job,
			c.lease,
			c.plan,
			c.strict,
		)
		if (err == nil) != c.ok {
			t.Errorf("%s: insert = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// TestClaimTableRefusesADamagedRefusal sends refusals whose blocker, address and
// case do not agree straight to the database. A good row of each kind goes in.
func TestClaimTableRefusesADamagedRefusal(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	const insert = `INSERT INTO workspace_claims
(id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
 lease_ends_at_ms, renewed_at_ms, plan_id, blocker_id, overlap_address, refusal_case)
VALUES (?, ?, ?, 'sv-acme', '["a"]', 'ada', 'job-1', '', ?, 1, 0, 0, 0, 'pln-1', ?, ?, ?)`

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
		_, err := s.conn.ExecContext(
			t.Context(), insert, "clm-"+c.name, ws.String(), i+1, c.state, c.blocker, c.address, c.refusal,
		)
		if (err == nil) != c.ok {
			t.Errorf("%s: insert = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// TestClaimTableRefusesADamagedWholeClaim sends claims of the whole workspace whose
// addresses, base and mark for no state do not agree straight to the database. A
// good row of each kind goes in.
func TestClaimTableRefusesADamagedWholeClaim(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	_, ws := workspacetest.SeedClaimWorkspace(t, s)

	const insert = `INSERT INTO workspace_claims
(id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, plan_id,
 strict_case, no_state)
VALUES (?, ?, ?, ?, ?, '@server', 'job-1', '', 'accepted', 1, 'pln-1', ?, ?)`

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
		_, err := s.conn.ExecContext(
			t.Context(), insert, "clm-"+c.name, ws.String(), i+1, c.base, c.addresses, c.strict, c.noState,
		)
		if (err == nil) != c.ok {
			t.Errorf("%s: insert = %v, want ok %v", c.name, err, c.ok)
		}
	}
}
