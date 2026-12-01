package postgres_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// redactionStoreFixture is one PostgreSQL store seen as the fixture of the
// job.RedactionStore conformance suite. The store gives the namespaces, the item
// keys and the audit log. The job store gives the two methods under test.
type redactionStoreFixture struct {
	*postgres.Store

	jobs postgres.JobStore
}

var _ jobtest.RedactionStoreFixture = (*redactionStoreFixture)(nil)

func TestRedactionStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobtest.RunRedactionStore(t, func(t *testing.T) jobtest.RedactionStoreFixture {
		t.Helper()

		s := open(t, base)

		return &redactionStoreFixture{Store: s, jobs: s.Jobs()}
	})
}

// ReserveLogVersion implements job.RedactionStore.
func (f *redactionStoreFixture) ReserveLogVersion(ctx context.Context, p job.LogVersionReserve) (job.LogRef, error) {
	return f.jobs.ReserveLogVersion(ctx, p)
}

// CommitLogVersion implements job.RedactionStore.
func (f *redactionStoreFixture) CommitLogVersion(ctx context.Context, c job.LogVersionCommit) (job.LogRef, error) {
	return f.jobs.CommitLogVersion(ctx, c)
}

// RedactItem implements job.RedactionStore.
func (f *redactionStoreFixture) RedactItem(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, fence namespace.Fence,
) (history.Redaction, error) {
	return f.jobs.RedactItem(ctx, r, targets, e, fence)
}

// SeedJob implements jobtest.RedactionStoreFixture. It stores the job id with
// one step, an item key record for each version, and the lookup row of each
// version.
func (f *redactionStoreFixture) SeedJob(t *testing.T, ns namespace.Name, id job.ID, versions []job.LogRef) {
	t.Helper()

	ctx := t.Context()

	stored, err := f.GetNamespace(ctx, ns)
	if err != nil {
		t.Fatalf("get namespace %s: %v", ns, err)
	}

	fence := stored.Fence()
	unit := history.Unit{Namespace: ns, Tool: "opentofu", ID: "unt-store"}
	at := time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)

	for i := range versions {
		ref, refErr := job.LogItem(unit, versions[i].ID).KeyRef()
		if refErr != nil {
			t.Fatalf("key ref of %s: %v", versions[i].ID, refErr)
		}

		k := secret.ItemKey{
			CreatedAt: at, ShreddedAt: time.Time{}, Ref: ref, ID: versions[i].ItemKey, WrapperID: "builtin-1",
			Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{1}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
		}
		if _, keyErr := f.CreateItemKey(ctx, k, fence); keyErr != nil {
			t.Fatalf("create item key of %s: %v", versions[i].ID, keyErr)
		}
	}

	if _, created, createErr := f.jobs.Create(ctx, seedJob(t, ns, id, versions), nil, fence, nil); createErr != nil ||
		!created {
		t.Fatalf("create job %s: created %v, error %v", id, created, createErr)
	}

	for i := range versions {
		insertErr := f.ExecForTest(ctx,
			`INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms)
			 SELECT $1, n.id, $2, 0, 'plan', 1, 0 FROM namespaces AS n WHERE n.name = $3`,
			versions[i].ID, string(id), ns.String())
		if insertErr != nil {
			t.Fatalf("insert log row of %s: %v", versions[i].ID, insertErr)
		}
	}
}

// seedJob returns a queued job with one step whose current log version is the
// last of versions.
func seedJob(t *testing.T, ns namespace.Name, id job.ID, versions []job.LogRef) job.Job {
	t.Helper()

	object, err := identity.UnitObject("opentofu", ns, "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	at := time.Date(2026, time.October, 17, 9, 0, 0, 0, time.UTC)
	last := versions[len(versions)-1]

	var step job.StepRecord
	step.Name = "plan"
	step.Token = 1
	step.StartedAt = at
	step.FinishedAt = at
	step.Log = &last
	step.Earlier = slices.Clone(versions[:len(versions)-1])

	var phase job.Phase
	phase.Kind = job.PhasePlan
	phase.Steps = []job.StepRecord{step}

	var spec job.Spec
	spec.Unit = object.WithUnitID("unt-store")
	spec.Operation = job.OperationPlan
	spec.Executor = job.ExecutorRunner
	spec.Location = job.Location{
		Connection: "github", Repository: "acme/infra", Ref: "main", Directory: "network", Revision: "abc123",
	}
	spec.LocationSource = job.LocationSourceRequest

	var j job.Job
	j.ID = id
	j.Spec = spec
	j.State = job.StateQueued
	j.Wait = job.WaitNone
	j.Phases = []job.Phase{phase}
	j.StartedBy = "al"
	j.Source = job.SourceAPI
	j.Verification = job.VerificationNone

	return j
}

// Job implements jobtest.RedactionStoreFixture.
func (f *redactionStoreFixture) Job(t *testing.T, id job.ID) job.Job {
	t.Helper()

	j, err := f.jobs.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get job %s: %v", id, err)
	}

	return j
}

// AuditEntries implements jobtest.RedactionStoreFixture.
func (f *redactionStoreFixture) AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error) {
	var out []audit.Entry

	for before := int64(0); ; {
		listing, err := f.List(ctx, ns, audit.Page{Size: audit.MaxPageSize, Before: before})
		if err != nil {
			return nil, fmt.Errorf("list audit: %w", err)
		}

		out = append(out, listing.Entries...)

		if n := len(listing.Entries); n > 0 {
			before = listing.Entries[n-1].Sequence
		}

		if !listing.More {
			break
		}
	}

	slices.SortFunc(out, func(a, b audit.Entry) int { return int(a.Sequence - b.Sequence) })

	return out, nil
}
