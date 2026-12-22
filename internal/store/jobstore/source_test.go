package jobstore_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

const resolvedCommit = "0123456789abcdef0123456789abcdef01234567"

// lostTx is a transaction whose source snapshot changes at each try.
type lostTx struct {
	*fakeTx
}

func (lostTx) UnitNamespace(context.Context, string) (namespace.Name, bool, error) {
	return testNamespace, true, nil
}

func (lostTx) CountOpen(context.Context, namespace.Name, string) (int, error) { return 0, nil }

func (lostTx) BeginSource(
	context.Context, *source.Request, job.ID, namespace.Fence,
) (source.Snapshot, bool, error) {
	var none source.Snapshot

	return none, false, fmt.Errorf("%w: the live snapshot changed", source.ErrConflict)
}

// TestCreateWithSourceLostSnapshot proves that a start that loses each race for
// the snapshot gives an error that a caller can retry, and writes no job.
func TestCreateWithSourceLostSnapshot(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(testClockMs).UTC()
	fake := newFakeTx(now)
	s := jobstore.New(changingRunner{tx: lostTx{fakeTx: fake}, beforeWrite: func() {}}, idempotency.JobStartRetention())

	j := testJob(testUnit(t), now)
	j.State = job.StateQueued
	j.Spec.Location.Connection, j.Spec.Location.Repository = "gh-1", "acme/infra"
	j.Spec.Location.Revision = resolvedCommit

	_, _, err := s.CreateWithSource(t.Context(), &job.SourceWrite{
		Job: &j, Dispatch: nil, Filter: portsource.Filter{
			Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: nil,
		}, Fence: testFence(), Entries: nil,
	})
	if !errors.Is(err, job.ErrSourceUnavailable) || len(fake.rows) != 0 {
		t.Errorf("CreateWithSource = %v with %d rows, want ErrSourceUnavailable and no job", err, len(fake.rows))
	}
}

// TestJobBodyRevisionSource proves that the body keeps how the server got the
// commit, and that a stored row cannot say that the server resolved a commit
// that is not a full commit ID.
func TestJobBodyRevisionSource(t *testing.T) {
	t.Parallel()

	j := fullJob(t)
	j.Spec.Location.Revision = resolvedCommit

	spec, err := j.Spec.WithRevisionSource(job.RevisionBranch)
	if err != nil {
		t.Fatalf("WithRevisionSource = %v", err)
	}

	j.Spec = spec

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	var got job.Job
	if err := jobstore.DecodeJobBody(body, &got); err != nil || got.Spec.RevisionSource() != job.RevisionBranch {
		t.Fatalf("DecodeBody = %q, %v; want branch", got.Spec.RevisionSource(), err)
	}

	for name, bad := range map[string]string{
		"an unknown source": strings.Replace(body, `"revisionSource":"branch"`, `"revisionSource":"trusted"`, 1),
		"a short commit":    strings.Replace(body, resolvedCommit, resolvedCommit[:7], 1),
		"no commit":         strings.Replace(body, resolvedCommit, "", 1),
	} {
		var damaged job.Job
		if err := jobstore.DecodeJobBody(bad, &damaged); bad == body || err == nil {
			t.Errorf("%s: DecodeBody gave no error", name)
		}
	}
}
