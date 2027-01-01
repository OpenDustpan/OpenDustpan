package storetest

import (
	"context"
	"crypto/sha256"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// JobBackup is what a SQL store gives the job backup case: the store that
// exports and stages the portable format, its job store, and the way to make
// a namespace and a unit.
type JobBackup struct {
	Store  JobInventoryStore
	Jobs   job.Store
	Domain jobtest.Domain
	// Namespaces reads the namespaces of the database, for the fence of a
	// reconcile of its jobs.
	Namespaces job.NamespaceReader
	// BeforeSwapCommit makes hook run before the commit of each try of the swap of a
	// restore, in its transaction. An error of hook fails the try. A nil hook removes it.
	BeforeSwapCommit func(hook func(context.Context) error)
}

// RunJobBackup proves that the values a job took by default survive a
// portable export, the stage of that export and the apply of the stage. The
// proxy logs and fixed profiles survive too, so a restored job reads the same
// revisions. The store keeps both in the body of the job row, which the backup
// copies as it is, so a restore must give back what the start wrote.
func RunJobBackup(t *testing.T, newBackup func(t *testing.T) JobBackup) {
	t.Helper()

	b := newBackup(t)
	ctx := t.Context()

	fence, err := b.Domain.CreateNamespace(ctx, "acme")
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	unit, err := b.Domain.CreateUnit(ctx, fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("create unit: %v", err)
	}

	want, pins := map[job.ID][]string{}, jobtest.NewPins(t, b.Domain, unit)
	proxyLogs := backedUpProxyLogs()

	for _, list := range [][]string{nil, {"pool"}, {"pool", "location", "profile"}} {
		j := job.Job{
			ID:          job.ID(ident.NewID(job.IDPrefix)),
			NamespaceID: "",
			Spec: job.Spec{
				Unit: unit, Operation: job.OperationPlan, Purpose: "", Executor: job.ExecutorRunner,
				Location: job.Location{
					Connection: "github", Repository: "acme/infra", Ref: "main", Directory: "network",
					Revision: "abc123",
				},
				LocationSource: job.LocationSourceRequest,
				Steps: []job.Step{{
					Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil,
					Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
				}},
				Pool: "rpl-default", Profiles: pins, Edits: nil, Delivery: "", Defaulted: list,
				RefProtected: false,
			},
			State:    job.StateQueued,
			Wait:     job.WaitNone,
			WaitsFor: "",
			Reason:   "",
			Phases: []job.Phase{
				{
					Kind:         job.PhasePlan,
					Operation:    "",
					Claims:       0,
					Executor:     "",
					Steps:        nil,
					ProxyLogs:    proxyLogs,
					StateVersion: "",
					Plan:         nil,
					Gates:        nil,
					Approvals:    nil,
					StartedAt:    time.Time{},
					FinishedAt:   time.Time{},
					Refusals:     nil,
					Waits:        0,
					HeldToken:    0,
					Decision:     nil,
					Earlier:      nil,
					ReportedAt:   time.Time{},
				},
			},
			Current:    0,
			StartedBy:  "al",
			Source:     job.SourceAPI,
			Agent:      "",
			AgentMode:  "",
			BreakGlass: nil,
			Intent:     nil, NoPush: nil,
			Cleanup:          nil,
			Delivery:         nil,
			Closed:           nil,
			Verification:     job.VerificationNone,
			VerificationNote: nil,
			IdempotencyKey:   "",
			RequestHash:      "",
			Version:          0,
			Trigger:          nil,
			CreatedAt:        time.Time{},
			UpdatedAt:        time.Time{},
			StateChangedAt:   time.Time{},
			StartedByID:      "",
			StartedWith:      "",
			Restored:         nil,
		}

		entry := audit.Entry{
			At: time.Now().UTC(), Namespace: unit.Namespace(), Subject: "al", IDPSubject: "", TokenID: "",
			Action: string(job.ActionUnitRunPlan), Object: unit.String(), Version: "", ValuePath: "",
			ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
			Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
			Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "",
			Origin: nil,
		}

		stored, created, createErr := b.Jobs.Create(ctx, j, nil, fence, []audit.Entry{entry})
		if createErr != nil || !created {
			t.Fatalf("create job: created %v, error %v", created, createErr)
		}

		want[stored.ID] = list
	}

	files, sum, descs := PortableFiles(t, b.Store)

	_, err = b.Store.StagePortable(ctx, PortableOpener(files), backup.WantOf(sum), descs, StageAs(t, b.Store))
	if err != nil {
		t.Fatalf("stage the portable backup: %v", err)
	}

	err = b.Store.ApplyStaging(ctx)
	if err != nil {
		t.Fatalf("apply the staged backup: %v", err)
	}

	for id, list := range want {
		got, getErr := b.Jobs.Get(ctx, id)
		if getErr != nil {
			t.Fatalf("get job %s after the restore: %v", id, getErr)
		}

		checkRestoredSpec(t, &got.Spec, list, pins)

		if !reflect.DeepEqual(got.Phases[0].ProxyLogs, proxyLogs) {
			t.Errorf("job %s: proxy logs after the restore = %+v, want %+v", id, got.Phases[0].ProxyLogs, proxyLogs)
		}
	}
}

// checkRestoredSpec checks the defaults and the profiles of a restored spec.
func checkRestoredSpec(t *testing.T, got *job.Spec, defaulted []string, pins []job.ProfilePin) {
	t.Helper()

	if !slices.Equal(got.Defaulted, defaulted) {
		t.Errorf("Spec.Defaulted after the restore = %v, want %v", got.Defaulted, defaulted)
	}

	if !reflect.DeepEqual(got.Profiles, pins) {
		t.Errorf("Spec.Profiles after the restore = %+v, want %+v", got.Profiles, pins)
	}
}

// backedUpProxyLogs returns the proxy logs of the jobs of the case: one that
// ended the phase with a log version and an end mark, and one with no record.
func backedUpProxyLogs() []job.ProxyLog {
	at := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)
	digest := strings.Repeat("ab", sha256.Size)

	return []job.ProxyLog{
		{
			Token:       1,
			Owner:       "runner-1",
			Session:     "rps-1",
			RulesDigest: digest,
			OpenedAt:    at,
			EndedAt:     at.Add(time.Minute),
			EndedPhase:  true,
			Counts:      proxyrecord.RecordCounts{Allowed: 2, Refused: 1},
			Log: &job.LogRef{
				ID: "jlv-1", ItemKey: "ik-1", Version: 1, Chunks: 1, SHA256: "", Size: 9, CreatedAt: at,
				ClosedAt: at.Add(time.Minute), ExpiresAt: at.Add(time.Hour), RedactedAt: time.Time{}, ReplacedBy: "",
				Matches: 0, Replaces: "",
			},
			Mark: &job.ProxyLogMark{Batches: 1, Missing: 3},
		},
		{
			Token: 2, Owner: "runner-2", Session: "rps-2", RulesDigest: digest, OpenedAt: at, EndedAt: time.Time{},
			EndedPhase: false, Counts: proxyrecord.RecordCounts{Allowed: 0, Refused: 0}, Log: nil, Mark: nil,
		},
	}
}

// JobInventoryStore can stage a portable backup, apply it, and read the
// inventory through its BackupStore.
type JobInventoryStore interface {
	PortableStore
	ApplyStaging(ctx context.Context) error
}

// RunJobInventoryRestore reads the inventory before any job reconcile.
func RunJobInventoryRestore(t *testing.T, h jobtest.Harness, src, dst JobInventoryStore, jobs job.Store) {
	t.Helper()

	jobtest.RunInventoryRestore(t, h, dst, jobs, func() func() {
		files, sum, descs := PortableFiles(t, src)
		return func() {
			t.Helper()
			for _, target := range []JobInventoryStore{src, dst} {
				_, err := target.StagePortable(
					t.Context(),
					PortableOpener(files),
					backup.WantOf(sum),
					descs,
					StageAs(t, target),
				)
				if err != nil {
					t.Fatalf("stage the job backup: %v", err)
				}
				if err = target.ApplyStaging(t.Context()); err != nil {
					t.Fatalf("apply the job backup: %v", err)
				}
			}
		}
	})
}
