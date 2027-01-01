package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobexpiry"
	"opendustpan.org/opendustpan/internal/jobexpiry/jobexpirytest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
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

func TestExpiryStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobexpirytest.Run(t, func(t *testing.T) jobexpirytest.Fixture {
		t.Helper()

		s := open(t, base)

		return &redactionStoreFixture{Store: s, jobs: s.Jobs()}
	})
}

// TestBackupKeepsTheRetentionPeriods proves that the export and the restore of a
// backup carry the end of the retention period of plans and log versions.
func TestBackupKeepsTheRetentionPeriods(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	s := open(t, base)

	jobexpirytest.RunBackup(t, &redactionStoreFixture{Store: s, jobs: s.Jobs()}, func(t *testing.T) {
		t.Helper()

		files, sum, descs := storetest.PortableFiles(t, s)

		_, err := s.StagePortable(
			t.Context(), storetest.PortableOpener(files), backup.WantOf(sum), descs, storetest.StageAs(t, s),
		)
		if err != nil {
			t.Fatalf("stage the portable backup: %v", err)
		}

		if err = s.ApplyStaging(t.Context()); err != nil {
			t.Fatalf("apply the staged backup: %v", err)
		}
	})
}

// TestBackupRefusesAWrongRetentionPeriod proves that a restore refuses a log version whose
// row does not hold the end of the retention period that its job records.
func TestBackupRefusesAWrongRetentionPeriod(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobexpirytest.RunDamagedBackup(t, func(t *testing.T) jobexpirytest.Fixture {
		t.Helper()

		s := open(t, base)

		return &redactionStoreFixture{Store: s, jobs: s.Jobs()}
	}, func(t *testing.T, f jobexpirytest.Fixture, id string, endMs int64) error {
		t.Helper()

		fixture, ok := f.(*redactionStoreFixture)
		if !ok {
			t.Fatalf("fixture = %T", f)
		}

		s := fixture.Store
		_, err := postgres.Pool(s).Exec(
			t.Context(), `UPDATE job_logs SET expires_at_ms = $1 WHERE id = $2`, endMs, id,
		)
		if err != nil {
			t.Fatalf("set the end of %s: %v", id, err)
		}

		files, sum, descs := storetest.PortableFiles(t, s)

		_, err = s.StagePortable(
			t.Context(), storetest.PortableOpener(files), backup.WantOf(sum), descs, storetest.StageAs(t, s),
		)

		return err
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

// ListExpired implements jobexpiry.Store.
func (f *redactionStoreFixture) ListExpired(ctx context.Context, q jobexpiry.Query) ([]jobexpiry.Item, error) {
	return f.jobs.ListExpired(ctx, q)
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

	j := seedJob(t, ns, id, versions)
	f.seedVersions(t, ns, &j, versions)
}

// SeedProxyLog implements jobtest.RedactionStoreFixture.
func (f *redactionStoreFixture) SeedProxyLog(t *testing.T, ns namespace.Name, id job.ID, version job.LogRef) {
	t.Helper()

	j := seedJob(t, ns, id, []job.LogRef{version})
	j.Phases[0].Steps = nil
	j.Phases[0].ProxyLogs = []job.ProxyLog{jobtest.SeededProxyLog(version)}

	f.seedVersions(t, ns, &j, []job.LogRef{version})
}

// planRowBody is the JSON body of a plan row, with the field names that the job
// store reads.
type planRowBody struct {
	ID               string         `json:"id"`
	ItemKey          string         `json:"itemKey"`
	StateVersion     string         `json:"stateVersion"`
	Parts            []planRowParts `json:"parts"`
	CreatedAt        time.Time      `json:"createdAt"`
	ExpiresAt        time.Time      `json:"expiresAt"`
	RedactedAt       time.Time      `json:"redactedAt"`
	ReservePhase     int            `json:"reservePhase"`
	ReserveOperation string         `json:"reserveOperation"`
	ReserveToken     int64          `json:"reserveToken"`
}

// planRowParts is one part in the body of a plan row.
type planRowParts struct {
	Kind       string `json:"kind"`
	SHA256     string `json:"sha256"`
	StoredMD5  string `json:"storedMd5"`
	Size       int64  `json:"size"`
	StoredSize int64  `json:"storedSize"`
	Secret     bool   `json:"secret"`
}

// preparedWithID returns a prepared key of ref whose record has the ID id.
func preparedWithID(t *testing.T, ref secret.ItemRef, id secret.ItemKeyID) secret.PreparedItemKey {
	t.Helper()

	p := secrettest.PreparedKey(t, ref)
	k := p.Record()
	k.ID = id

	out, err := secret.NewPreparedItemKey(k, p.Started(), p.Deadline())
	if err != nil {
		t.Fatalf("prepare item key %s: %v", id, err)
	}

	return out
}

// SeedPlan implements jobtest.RedactionStoreFixture. It stores the job id with
// one plan phase that holds plan, the plan row, and the item key record of the
// plan.
func (f *redactionStoreFixture) SeedPlan(
	t *testing.T, ns namespace.Name, id job.ID, state job.State, plan job.PlanRef,
) {
	t.Helper()

	ctx := t.Context()

	stored, err := f.GetNamespace(ctx, ns)
	if err != nil {
		t.Fatalf("get namespace %s: %v", ns, err)
	}

	fence := stored.Fence()
	unit := history.Unit{Namespace: ns, Tool: "opentofu", ID: "unt-store"}

	ref, err := job.PlanItem(unit, plan.ID).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", plan.ID, err)
	}

	if _, keyErr := f.SeedItemKey(ctx, preparedWithID(t, ref, plan.ItemKey), fence); keyErr != nil {
		t.Fatalf("create item key of %s: %v", plan.ID, keyErr)
	}

	var noLog job.LogRef

	j := seedJob(t, ns, id, []job.LogRef{noLog})
	j.Phases[0].Steps = nil
	j.Phases[0].Plan = &plan

	f.makeUnitLive(t, ns)

	if _, created, createErr := f.jobs.Create(ctx, j, nil, fence, nil); createErr != nil || !created {
		t.Fatalf("create job %s: created %v, error %v", id, created, createErr)
	}

	body := planRowBody{
		ID: plan.ID, ItemKey: string(plan.ItemKey), StateVersion: plan.StateVersion, Parts: nil,
		CreatedAt: plan.CreatedAt, ExpiresAt: plan.ExpiresAt, RedactedAt: plan.RedactedAt,
		ReservePhase: 0, ReserveOperation: "", ReserveToken: 0,
	}

	for _, p := range plan.Parts {
		body.Parts = append(body.Parts, planRowParts{
			Kind: string(p.Kind), SHA256: p.SHA256, StoredMD5: p.StoredMD5, Size: p.Size, StoredSize: p.StoredSize,
			Secret: p.Secret,
		})
	}

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode plan row %s: %v", plan.ID, err)
	}

	insertErr := f.ExecForTest(ctx,
		`INSERT INTO job_plans (id, namespace_id, job_id, body, created_at_ms, expires_at_ms)
		 SELECT $1, n.id, $2, $3, $4, $5 FROM namespaces AS n WHERE n.name = $6`,
		plan.ID, string(id), string(raw), plan.CreatedAt.UnixMilli(), plan.ExpiresAt.UnixMilli(), ns.String())
	if insertErr != nil {
		t.Fatalf("insert plan row of %s: %v", plan.ID, insertErr)
	}

	// The job starts queued. The row takes the state that the case asks for.
	stateErr := f.ExecForTest(ctx, `UPDATE jobs SET state = $1 WHERE id = $2`, string(state), string(id))
	if stateErr != nil {
		t.Fatalf("set the state of job %s: %v", id, stateErr)
	}
}

// PlanRecord implements jobtest.RedactionStoreFixture.
func (f *redactionStoreFixture) PlanRecord(t *testing.T, ns namespace.Name, id string) job.PlanRef {
	t.Helper()

	rec, err := f.jobs.Plan(t.Context(), ns, id)
	if err != nil || rec.Plan == nil {
		t.Fatalf("read plan %s: %+v, %v", id, rec, err)
	}

	return *rec.Plan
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

// EndJob implements jobexpirytest.Fixture.
func (f *redactionStoreFixture) EndJob(t *testing.T, id job.ID) {
	t.Helper()

	err := f.ExecForTest(t.Context(), `UPDATE jobs SET state = $1 WHERE id = $2`, string(job.StateFailed), string(id))
	if err != nil {
		t.Fatalf("end the job %s: %v", id, err)
	}
}

// seedVersions stores the job j, an item key record for each version, and the
// lookup row of each version. The versions are of the step of j, or of its proxy
// log when j has no step.
func (f *redactionStoreFixture) seedVersions(t *testing.T, ns namespace.Name, j *job.Job, versions []job.LogRef) {
	t.Helper()

	step := job.ProxyLogStep
	if len(j.Phases[0].Steps) > 0 {
		step = j.Phases[0].Steps[0].Name
	}

	ctx := t.Context()

	stored, err := f.GetNamespace(ctx, ns)
	if err != nil {
		t.Fatalf("get namespace %s: %v", ns, err)
	}

	fence := stored.Fence()
	unit := history.Unit{Namespace: ns, Tool: "opentofu", ID: "unt-store"}

	for i := range versions {
		ref, refErr := job.LogItem(unit, versions[i].ID).KeyRef()
		if refErr != nil {
			t.Fatalf("key ref of %s: %v", versions[i].ID, refErr)
		}

		if _, keyErr := f.SeedItemKey(ctx, preparedWithID(t, ref, versions[i].ItemKey), fence); keyErr != nil {
			t.Fatalf("create item key of %s: %v", versions[i].ID, keyErr)
		}
	}

	f.makeUnitLive(t, ns)

	if _, created, createErr := f.jobs.Create(ctx, *j, nil, fence, nil); createErr != nil ||
		!created {
		t.Fatalf("create job %s: created %v, error %v", j.ID, created, createErr)
	}

	for i := range versions {
		insertErr := f.ExecForTest(ctx,
			`INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
			 SELECT $1, n.id, $2, 0, $3, 1, 0, $4 FROM namespaces AS n WHERE n.name = $5`,
			versions[i].ID, string(j.ID), step, versions[i].ExpiresAt.UnixMilli(), ns.String())
		if insertErr != nil {
			t.Fatalf("insert log row of %s: %v", versions[i].ID, insertErr)
		}
	}
}

// makeUnitLive makes the unit of the seeded jobs live in the inventory of the
// namespace ns: the job store creates a job only on a live unit.
func (f *redactionStoreFixture) makeUnitLive(t *testing.T, ns namespace.Name) {
	t.Helper()

	err := f.ExecForTest(t.Context(),
		`INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms)
		 VALUES ($1, 'opentofu', 'unt-store', 'unt-store', 'unt-store', 0) ON CONFLICT DO NOTHING`, ns.String())
	if err != nil {
		t.Fatalf("make the unit live in the inventory: %v", err)
	}
}
