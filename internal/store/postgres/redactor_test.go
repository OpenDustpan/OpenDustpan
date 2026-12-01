package postgres_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// redactorRefusals drops every out-of-scope refusal. The cases of the redactor
// suite write no blob.
type redactorRefusals struct{}

func (redactorRefusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	return nil
}

func (redactorRefusals) RecordMismatch(context.Context, namespace.ID, string) error {
	return nil
}

// redactorFixture is one PostgreSQL store seen as the fixture of the
// history.Redactor suite for the plans or the log versions of the job model.
// Redact is job.ArtifactStores over the real job store, blob store and item
// sealer.
type redactorFixture struct {
	*redactionStoreFixture

	art  *job.ArtifactStores
	kind secret.ItemKind
	next atomic.Int64
}

var _ historytest.RedactorFixture = (*redactorFixture)(nil)

func TestArtifactStoreRedactorConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	t.Run("plans", func(t *testing.T) {
		t.Parallel()
		historytest.RunRedactor(t, historytest.JobArtifactSituations(), func(t *testing.T) historytest.RedactorFixture {
			t.Helper()

			return newRedactorFixture(t, base, secret.ItemKindPlan)
		})
	})

	t.Run("job logs", func(t *testing.T) {
		t.Parallel()
		historytest.RunRedactor(t, historytest.JobLogSituations(), func(t *testing.T) historytest.RedactorFixture {
			t.Helper()

			return newRedactorFixture(t, base, secret.ItemKindJobLog)
		})
	})
}

// newRedactorFixture builds a fresh store, a blob store and the item sealer, and
// the job.ArtifactStores over them.
func newRedactorFixture(t *testing.T, base string, kind secret.ItemKind) *redactorFixture {
	t.Helper()

	s := open(t, base)

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	itemBlobs, err := secret.NewItemKeyBlobs(blobs, redactorRefusals{}, redactorRefusals{})
	if err != nil {
		t.Fatalf("item key blobs: %v", err)
	}

	sealer, err := secret.NewItemKeySealer(secret.ItemSealerConfig{
		Index: s, Blobs: itemBlobs, Wrapper: wrapper, Namespaces: s, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("item sealer: %v", err)
	}

	artifactBlobs, err := job.NewArtifactBlobs(blobs, redactorRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	art, err := job.NewArtifactStore(job.ArtifactStoreConfig{
		Records: s.Jobs(), Redactions: s.Jobs(), Jobs: s.Jobs(), Blobs: artifactBlobs, Sealer: sealer, Namespaces: s,
		Now: time.Now,
	})
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}

	return &redactorFixture{
		redactionStoreFixture: &redactionStoreFixture{Store: s, jobs: s.Jobs()},
		art:                   art,
		kind:                  kind,
		next:                  atomic.Int64{},
	}
}

// Redact implements history.Redactor.
func (f *redactorFixture) Redact(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, fence namespace.Fence,
) (history.Redaction, error) {
	stored, err := f.art.Redact(ctx, r, targets, e, fence)
	if err != nil {
		return stored, fmt.Errorf("redact: %w", err)
	}

	return stored, nil
}

// Seed implements historytest.RedactorFixture. The unit of the item is the unit
// of the store fixture, and the suite uses the reference that Seed returns.
func (f *redactorFixture) Seed(
	t *testing.T, unit history.Unit, s historytest.Situation, _ namespace.Fence,
) history.ItemRef {
	t.Helper()

	n := strconv.FormatInt(f.next.Add(1), 10)
	id := job.ID("job-redactor-" + n)
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)
	stored := history.Unit{Namespace: unit.Namespace, Tool: "opentofu", ID: "unt-store"}

	if f.kind == secret.ItemKindPlan {
		state := job.StateSucceeded
		if s == historytest.SituationRunning {
			state = job.StateRunning
		}

		plan := job.PlanRef{
			ID: job.PlanIDPrefix + n, ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1",
			Parts: []job.PlanPart{{
				Kind: job.OutputPlanDisplay, Size: 1, SHA256: "a1", Secret: false, StoredSize: 2,
				StoredMD5: "00000000000000000000000000000000",
			}},
			CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		}

		f.SeedPlan(t, unit.Namespace, id, state, plan)

		return job.PlanItem(stored, plan.ID)
	}

	versions := redactorVersions(n, s, at)
	f.SeedJob(t, unit.Namespace, id, versions)

	return job.LogItem(stored, versions[0].ID)
}

// redactorVersions returns the log versions of a step in the situation s,
// oldest first. The item of the suite is the first one. An old version has a
// later version that replaces it. A running version is open.
func redactorVersions(n string, s historytest.Situation, at time.Time) []job.LogRef {
	first := job.LogRef{
		ID: job.LogVersionIDPrefix + n + "-1", ItemKey: secret.NewItemKeyID(), Version: 1, Chunks: 1, SHA256: "a1",
		Size: 1, CreatedAt: at, ClosedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention),
		RedactedAt: time.Time{}, ReplacedBy: "", Matches: 0, Replaces: "",
	}

	switch s {
	case historytest.SituationRunning:
		first.ClosedAt = time.Time{}

		return []job.LogRef{first}
	case historytest.SituationOld:
		second := first
		second.ID = job.LogVersionIDPrefix + n + "-2"
		second.ItemKey = secret.NewItemKeyID()
		second.Version = 2
		second.Replaces = first.ID

		return []job.LogRef{first, second}
	default:
		return []job.LogRef{first}
	}
}

// Mark implements historytest.RedactorFixture. The job store marks an item with
// the time of the redaction, and the redaction log holds its ID.
func (f *redactorFixture) Mark(ctx context.Context, item history.ItemRef) (history.RedactionID, error) {
	var redactedAt time.Time

	if f.kind == secret.ItemKindPlan {
		rec, err := f.jobs.Plan(ctx, item.Unit.Namespace, item.Item)
		if err != nil || rec.Plan == nil {
			return "", history.ErrItemNotFound
		}

		redactedAt = rec.Plan.RedactedAt
	} else {
		rec, err := f.jobs.Log(ctx, item.Unit.Namespace, item.Item)
		if err != nil || rec.Log == nil {
			return "", history.ErrItemNotFound
		}

		redactedAt = rec.Log.RedactedAt
	}

	if redactedAt.IsZero() {
		return "", nil
	}

	red, err := f.RedactionOf(ctx, item)
	if err != nil {
		return "", fmt.Errorf("redaction of %s: %w", item.Item, err)
	}

	return red.ID, nil
}
