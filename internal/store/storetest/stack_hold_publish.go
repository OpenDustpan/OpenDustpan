package storetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/stack"
)

// HeldPublicationStore reads committed state after a publication attempt.
type HeldPublicationStore interface {
	StackHoldStore
	JournalBatches(ctx context.Context, id stack.ID, update stack.UpdateID) ([]stack.JournalBatchRef, error)
	CheckpointByUpdate(ctx context.Context, ref stack.Ref, id stack.UpdateID) (stack.Checkpoint, error)
}

type publishHeld func(ctx context.Context, in *changehold.Release, attempt *changehold.StagedReplay) ([]blob.Key, error)

// CheckPublishHeldStack exercises the SQL boundary after the scoped writer
// has computed the attempt metadata. No blob access occurs in a transaction.
func CheckPublishHeldStack(
	t *testing.T,
	s HeldPublicationStore,
	f StackHoldFixture,
	read func(in *changehold.Release) (*changehold.StackReplay, error),
	publish publishHeld,
) {
	t.Helper()
	in := seedHeldJournal(t, f.Seed)
	f.Seed("UPDATE updates SET version = 2, lease_expires_at_ms = 9999999999999 WHERE id = 'up-1'")
	f.Seed("INSERT INTO collections(id,namespace,name_key,name,created_at_ms) VALUES ('col-a','acme','web','web',1)")
	f.Seed(
		"INSERT INTO collection_members(unit_id,namespace,collection_key,assigned_at_ms) VALUES ('stk-a','acme','web',1)",
	)
	snapshot, err := read(in)
	if err != nil {
		t.Fatal(err)
	}
	cp := replayAttempt(t, snapshot)
	staged := stageForPublish(t, snapshot, &cp)
	checkPublishRefusals(t, in, snapshot, publish, &cp)
	f.Seed("UPDATE update_journal SET size = 2")
	keys, err := publish(t.Context(), in, staged)
	if !errors.Is(err, changehold.ErrChanged) || len(keys) != 0 {
		t.Fatalf("changed batch: %v", err)
	}
	f.Seed("UPDATE update_journal SET size = 1")
	f.Fault(true)
	keys, err = publish(t.Context(), in, staged)
	f.Fault(false)
	if err == nil || !strings.Contains(err.Error(), "injected fault") || len(keys) != 0 {
		t.Fatalf("audit rollback: %v", err)
	}
	checkRolledBackReplay(t, s, snapshot)
	// The attempt owns its snapshot and checkpoint metadata.
	snapshot.Batches[0].Size++
	cp.Features[0] = "changed"
	cp.Deployment[0] = 'x'
	keys, err = publish(t.Context(), in, staged)
	if err != nil || len(keys) != 1 || keys[0] != snapshot.Batches[0].Key {
		t.Fatalf("publish held stack returned %d keys, %v", len(keys), err)
	}
	checkPublishedReplay(t, s, snapshot, &cp)
}

func replayAttempt(t *testing.T, r *changehold.StackReplay) stack.Checkpoint {
	t.Helper()
	var cp stack.Checkpoint
	cp.Update, cp.Ref, cp.Lease = r.Writer.ID, r.Writer.Ref, r.Writer.Lease.Digest
	cp.Origin = r.Writer.Origin()
	cp.SavedAt, cp.AttemptStartedAt = r.Writer.ReadAt, r.Writer.ReadAt
	cp.SchemaVersion = 3
	cp.Features = []string{"original"}
	cp.Deployment = []byte(`{"resources":[]}`)
	cp.Digest = sha256.Sum256(cp.Deployment)
	cp.BlobKey = "namespaces/ns-a/pulumi/stk-a/up-1/0-attempta"
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write(cp.Deployment); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	stored := blob.DigestBytes(buf.Bytes())
	cp.BlobSize, cp.BlobMD5 = stored.Size, stored.MD5
	return cp
}

func stageForPublish(t *testing.T, r *changehold.StackReplay, cp *stack.Checkpoint) *changehold.StagedReplay {
	t.Helper()
	attempt, err := changehold.StageReplay(r, cp, r.Fence)
	if err != nil {
		t.Fatal(err)
	}
	return attempt
}

func checkPublishRefusals(
	t *testing.T,
	in *changehold.Release,
	r *changehold.StackReplay,
	publish publishHeld,
	cp *stack.Checkpoint,
) {
	t.Helper()
	missing := *cp
	missing.AttemptStartedAt = time.Time{}
	if _, err := changehold.StageReplay(r, &missing, r.Fence); !errors.Is(err, changehold.ErrInvalid) {
		t.Fatalf("no attempt start: %v", err)
	}
	wrong := *cp
	wrong.Digest[0]++
	if _, err := changehold.StageReplay(r, &wrong, r.Fence); !errors.Is(err, stack.ErrCheckpointMismatch) {
		t.Fatalf("bad deployment digest: %v", err)
	}
	other := *cp
	other.Lease[0]++
	if _, err := changehold.StageReplay(r, &other, r.Fence); !errors.Is(err, changehold.ErrInvalid) {
		t.Fatalf("wrong lease: %v", err)
	}
	other = *cp
	other.BlobKey = "namespaces/ns-b/pulumi/stk-a/up-1/0-attempta"
	if _, err := changehold.StageReplay(r, &other, r.Fence); !errors.Is(err, stack.ErrCheckpointKey) {
		t.Fatalf("wrong namespace: %v", err)
	}
	expired := *cp
	expired.AttemptStartedAt = expired.AttemptStartedAt.Add(-time.Hour)
	refused := func(ctx context.Context, stage *changehold.StagedReplay, want error) {
		t.Helper()
		keys, err := publish(ctx, in, stage)
		if !errors.Is(err, want) || len(keys) != 0 {
			t.Fatalf("publication returned %d keys, %v, want %v", len(keys), err, want)
		}
	}
	refused(t.Context(), nil, changehold.ErrInvalid)
	refused(t.Context(), stageForPublish(t, r, &expired), blob.ErrAttemptExpired)
	refused(changehold.WithPulumiCancel(t.Context()), stageForPublish(t, r, cp), changehold.ErrHeld)
}

func checkRolledBackReplay(t *testing.T, s HeldPublicationStore, r *changehold.StackReplay) {
	t.Helper()
	checkWriterUnchanged(t, s, r.Writer.Ref)
	if _, err := s.CheckpointByUpdate(t.Context(), r.Writer.Ref, r.Writer.ID); !errors.Is(err, stack.ErrNoState) {
		t.Fatalf("checkpoint after rollback: %v", err)
	}
	batches, err := s.JournalBatches(t.Context(), r.StackID, r.Writer.ID)
	if err != nil || !slices.Equal(batches, r.Batches) {
		t.Fatalf("journal lost on rollback: %v", err)
	}
}

func checkPublishedReplay(t *testing.T, s HeldPublicationStore, r *changehold.StackReplay, cp *stack.Checkpoint) {
	t.Helper()
	checkStackReleaseCounts(t, s, 0, 1)
	checkCanceledWriter(t, s, r.Writer.Ref)
	stored, err := s.CheckpointByUpdate(t.Context(), r.Writer.Ref, r.Writer.ID)
	if err != nil || stored.Digest != cp.Digest || stored.BlobKey != cp.BlobKey ||
		!slices.Equal(stored.Features, []string{"original"}) {
		t.Fatalf("checkpoint after release: %v", err)
	}
	batches, err := s.JournalBatches(t.Context(), r.StackID, r.Writer.ID)
	if err != nil || len(batches) != 0 {
		t.Fatalf("journal after release: %v", err)
	}
}
