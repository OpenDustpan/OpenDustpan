package runnerapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestStrictConflictAudit checks the decision before the response drops the
// strict cause in favor of a shared address.
func TestStrictConflictAudit(t *testing.T) { t.Parallel(); testWaitRegister(t) }

func TestStrictWaitRegister(t *testing.T) { t.Parallel(); testWaitRegister(t) }

func testWaitRegister(t *testing.T) {
	t.Helper()
	for name, tc := range map[string]strictAuditCase{
		"strict holder":      {true, false, "aws_instance.b", workspace.StrictDataSource},
		"strict applicant":   {false, true, "aws_instance.b", workspace.StrictDataSource},
		"both strict":        {true, true, "aws_instance.b", workspace.StrictDataSource},
		"different cases":    {true, false, "aws_instance.b", workspace.StrictDataSourceUnproven},
		"ordinary overlap":   {false, false, "aws_instance.b", workspace.StrictNone},
		"disjoint applicant": {false, true, "aws_instance.z", workspace.StrictDataSource},
		"disjoint":           {true, false, "aws_instance.z", workspace.StrictDataSource},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.check(t)
		})
	}
}

func (w *claimWorld) checkWait(t *testing.T, want workspace.StrictCase, id, holder string) {
	t.Helper()
	err := w.store.WithClaims(t.Context(), workspace.ID(w.wsID), w.env.fence, func(tx workspace.ClaimTx) error {
		rows, err := tx.Waits(t.Context())
		if err != nil {
			return err
		}
		if want == workspace.StrictNone {
			if len(rows) != 0 {
				t.Fatal("ordinary overlap queued")
			}
		} else if len(rows) != 1 || rows[0].Seq != 1 || rows[0].ClaimID != id || rows[0].HolderID != holder || rows[0].JobID != "job-2" {
			t.Fatal("wrong strict wait")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type strictAuditCase struct {
	holder, incoming bool
	address          string
	want             workspace.StrictCase
}

func (tc strictAuditCase) check(t *testing.T) {
	t.Helper()
	w := newClaimWorld(t, allowAllAuthorizer{})
	w.plans.data["job-1"] = tc.holder
	w.plans.data["job-2"] = tc.incoming
	w.plans.gone["job-2"] = tc.want == workspace.StrictDataSourceUnproven
	first := w.registerClaim(t, "job-1", "aws_instance.b")
	refused := w.refuseOverlap(t, tc.address)
	if refused.Code != protocol.ErrorClaimOverlap || !strings.Contains(refused.Message, first.ID) {
		t.Fatal("wrong refusal code or blocker")
	}

	claims := w.listClaims(t).Claims
	if len(claims) != 2 {
		t.Fatalf("got %d claims, want two", len(claims))
	}
	reason := job.BlockCaseReason(first.ID, string(tc.want))
	if tc.address == "aws_instance.b" {
		wantRefusedClaim(t, claims[1], first.ID)
		if claims[1].RefusalCase != "" || !strings.Contains(refused.Message, tc.address) ||
			strings.Contains(refused.Message, "data-source") {
			t.Fatal("shared address lost precedence")
		}
		reason = job.BlockReason(first.ID, tc.address)
	}
	w.checkConflictRecord(t, claims[1].ID, first.ID, tc.want)
	w.checkConflictBlock(t, reason)
	w.checkWait(t, tc.want, claims[1].ID, first.ID)
}

func (w *claimWorld) checkConflictRecord(t *testing.T, id, blocker string, want workspace.StrictCase) {
	t.Helper()
	entries := w.store.Entries()
	if len(entries) != 2 {
		t.Fatalf("got %d claim records, want accept and refusal", len(entries))
	}
	e := &entries[1]
	if e.Namespace != w.unit.Namespace() || e.ObjectID != id || e.Subject != history.ServerSubject ||
		e.JobID != "job-2" ||
		e.Reason != "claim "+id+" refused: blocked by claim "+blocker ||
		e.Object != entries[0].Object {
		t.Fatal("wrong refusal scope, subject or reason")
	}
	if e.PrincipalKind != audit.PrincipalKindService || e.Action != string(identity.ActionUnitClaimRegister) ||
		e.Outcome != audit.OutcomeSuccess || e.Object != w.unit.String() {
		t.Fatal("wrong actor, action, outcome or unit on the recorded refusal")
	}
	checkStrictCause(t, e, want)
}

func checkStrictCause(t *testing.T, e *audit.Entry, want workspace.StrictCase) {
	t.Helper()

	var causes []string
	for _, c := range e.Changes {
		if c.Key == "strictConflict" {
			causes = append(causes, c.New)
		}
	}
	if want == workspace.StrictNone && len(causes) == 0 {
		return
	}
	if want == workspace.StrictNone || len(causes) != 1 || causes[0] != string(want) {
		t.Fatalf("want exactly the strict cause %q", want)
	}
}

func (w *claimWorld) checkConflictBlock(t *testing.T, reason string) {
	t.Helper()
	if got := w.jobOf(t, "job-2"); got.State != job.StateBlocked || got.Reason != reason {
		t.Fatal("wrong terminal state or reason")
	}
	w.checkBlockEntries(t, "job-2", reason, 1)
}

func (w *claimWorld) checkBlockEntries(t *testing.T, jobID, reason string, want int) {
	t.Helper()

	listing, err := w.env.store.audit.List(
		t.Context(),
		w.unit.Namespace(),
		audit.Page{Size: audit.MaxPageSize, Before: 0},
	)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.JobID != jobID || e.Action != string(job.ActionRunnerClaim) {
			continue
		}
		count++
		if e.Outcome != audit.OutcomeDenied || e.Reason != reason || e.Subject != history.ServerSubject ||
			e.Namespace != w.unit.Namespace() || e.Object != w.unit.String() || e.ObjectID != w.unit.UnitID() {
			t.Fatal("wrong block audit")
		}
	}
	if count != want {
		t.Fatalf("got %d runner claim decisions, want %d", count, want)
	}
}

type restoredStore struct {
	workspace.ClaimStore

	change func(*workspace.Claim)
}

func (s restoredStore) WithClaims(
	ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(workspace.ClaimTx) error,
) error {
	return s.ClaimStore.WithClaims(ctx, ws, fence, func(tx workspace.ClaimTx) error {
		return fn(restoredTx{tx, s.change})
	})
}

type restoredTx struct {
	workspace.ClaimTx

	change func(*workspace.Claim)
}

func (tx restoredTx) Claims(ctx context.Context) ([]workspace.Claim, error) {
	rows, err := tx.ClaimTx.Claims(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		tx.change(&rows[0])
	}
	return rows, nil
}

func TestStrictConflictRestored(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*workspace.Claim){
		"empty set":       func(c *workspace.Claim) { c.Addresses = nil },
		"duplicate":       func(c *workspace.Claim) { c.Addresses = []string{"aws_instance.b", "aws_instance.b"} },
		"empty principal": func(c *workspace.Claim) { c.Principal = "" },
		"empty base":      func(c *workspace.Claim) { c.Base = "" },
		"ended":           func(c *workspace.Claim) { c.EndedAt = time.UnixMilli(1_700_000_000_000).UTC() },
		"workspace":       func(c *workspace.Claim) { c.WorkspaceID = "ws-canary" },
		"case":            func(c *workspace.Claim) { c.StrictCase = "case-canary" },
		"missing ID":      func(c *workspace.Claim) { c.ID = "" },
		"missing plan":    func(c *workspace.Claim) { c.PlanID = "" },
		"no job":          func(c *workspace.Claim) { c.JobID = "" },
		"refusal":         func(c *workspace.Claim) { c.BlockerID = "clm-canary" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRestoredConflict(t, "job-2", change)
		})
	}
}

func TestStrictConflictRestoredRetry(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*workspace.Claim){
		"workspace":       func(c *workspace.Claim) { c.WorkspaceID = "ws-canary" },
		"missing blocker": func(c *workspace.Claim) { c.BlockerID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkRestoredConflict(t, "job-1", func(c *workspace.Claim) {
				c.State = workspace.ClaimRefused
				c.BlockerID = "clm-canary"
				c.OverlapAddress = "aws_instance.b"
				change(c)
			})
		})
	}
}

func checkRestoredConflict(t *testing.T, jobID string, change func(*workspace.Claim)) {
	t.Helper()

	w := newClaimWorldStore(t, allowAllAuthorizer{},
		func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(*runnerapi.Config) {},
		func(s workspace.ClaimStore) workspace.ClaimStore { return restoredStore{s, change} })
	w.plans.data["job-1"] = true
	w.registerClaim(t, "job-1", "aws_instance.b")
	before := w.jobOf(t, jobID)
	status, raw := w.call(t, http.MethodPost, claimPath(w.wsID), w.bearer(jobID),
		registerBody(w, jobID, "aws_instance.b"))
	answer := decodeClaimError(t, raw)
	if status != http.StatusUnprocessableEntity || answer.Code != protocol.ErrorUnprocessable ||
		answer.Message != workspace.ErrClaimInvalid.Error() || strings.Contains(string(raw), "canary") {
		t.Fatalf("expected generic invalid claim, got status %d", status)
	}
	w.checkBlockEntries(t, jobID, "", 0)
	after := w.jobOf(t, jobID)
	if len(w.store.Entries()) != 1 || len(w.listClaims(t).Claims) != 1 ||
		before.State != after.State || before.Reason != after.Reason {
		t.Fatal("invalid holder changed claims, job or audit")
	}
}

type failedWaitStore struct {
	workspace.ClaimStore

	failRead *atomic.Bool
}

func (s failedWaitStore) WithClaims(
	ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(workspace.ClaimTx) error,
) error {
	return s.ClaimStore.WithClaims(ctx, ws, fence, func(tx workspace.ClaimTx) error {
		return fn(failedWaitTx{tx, s.failRead.Load()})
	})
}

type failedWaitTx struct {
	workspace.ClaimTx

	failRead bool
}

func (tx failedWaitTx) Waits(ctx context.Context) ([]workspace.ClaimWait, error) {
	if tx.failRead {
		return nil, fmt.Errorf("namespace-canary holder-canary: %w", workspace.ErrInvalidWait)
	}
	return tx.ClaimTx.Waits(ctx)
}

func (tx failedWaitTx) InsertWait(ctx context.Context, row workspace.ClaimWait) error {
	if tx.failRead {
		return tx.ClaimTx.InsertWait(ctx, row)
	}
	return fmt.Errorf("job-canary owner-canary plan-canary: %w", workspace.ErrInvalidWait)
}

func TestStrictWaitRegisterRollback(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ read, holder bool }{
		"read with strict holder":      {true, true},
		"read with strict applicant":   {true, false},
		"insert with strict holder":    {false, true},
		"insert with strict applicant": {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkWaitRollback(t, tc.read, tc.holder)
		})
	}
}

func checkWaitRollback(t *testing.T, read, holder bool) {
	t.Helper()
	var failRead atomic.Bool
	log := newTestAudit()
	w := newClaimWorldStore(
		t,
		allowAllAuthorizer{},
		func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) { cfg.Audit = log },
		func(s workspace.ClaimStore) workspace.ClaimStore { return failedWaitStore{s, &failRead} },
	)
	w.plans.data["job-1"] = holder
	w.plans.data["job-2"] = !holder
	w.registerClaim(t, "job-1", "aws_instance.a")
	failRead.Store(read)
	before := w.jobOf(t, "job-2")
	status, raw := w.call(
		t,
		http.MethodPost,
		claimPath(w.wsID),
		w.bearer("job-2"),
		registerBody(w, "job-2", "aws_instance.b"),
	)
	answer := decodeClaimError(t, raw)
	if status != http.StatusUnprocessableEntity || answer.Code != protocol.ErrorUnprocessable ||
		answer.Message != workspace.ErrClaimInvalid.Error() ||
		strings.Contains(string(raw), "canary") {
		t.Fatalf("invalid wait response: %d", status)
	}
	after := w.jobOf(t, "job-2")
	if before.State != after.State || before.Reason != after.Reason || len(w.store.Entries()) != 1 ||
		len(w.listClaims(t).Claims) != 1 {
		t.Fatal("failed wait changed job, claims or claim audit")
	}
	w.checkBlockEntries(t, "job-2", "", 0)
	checkWaitDenial(t, w, log)
}

func checkWaitDenial(t *testing.T, w *claimWorld, log *testAudit) {
	t.Helper()
	checkClaimDenial(t, w, log, "invalid-wait")
	entries := deniedEntries(t, log, string(identity.ActionUnitClaimRegister))
	if len(entries) != 1 || entries[0].Reason != "invalid-wait on POST "+runnerapi.PathWorkspaceClaims ||
		entries[0].Namespace != w.unit.Namespace() || entries[0].Subject != "ada" ||
		strings.Contains(fmt.Sprint(entries), "canary") {
		t.Fatal("wrong invalid-wait denial")
	}
}
