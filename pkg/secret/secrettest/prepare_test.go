package secrettest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

// wrapKeyBytes is the size of a key-encryption key.
const wrapKeyBytes = 32

// dropRefusals is a scopeaudit.Recorder that drops every refusal.
type dropRefusals struct{}

func (dropRefusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	return nil
}

// waitingPuts is a blob store whose writes wait for a time, or for the end of the
// context when wait is zero.
type waitingPuts struct {
	blob.Store

	wait time.Duration
}

// Put waits, and then writes the blob.
func (w waitingPuts) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if w.wait == 0 {
		<-ctx.Done()

		return fmt.Errorf("blob write: %w", ctx.Err())
	}

	timer := time.NewTimer(w.wait)
	defer timer.Stop()

	<-timer.C

	return w.Store.Put(ctx, key, r)
}

// slowPrepare returns the prepare of one item key with a sealer whose blob writes
// wait. It runs in a synctest bubble, so no wait takes real time.
func slowPrepare(t *testing.T, wait time.Duration) func(ctx context.Context) (secret.PreparedItemKey, error) {
	t.Helper()

	files, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := files.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	rig := secrettest.NewSealerRig(t, newMemItemKeys(time.Now), files)

	view, err := secret.NewItemKeyBlobs(waitingPuts{Store: files, wait: wait}, dropRefusals{}, rig.Mismatches)
	if err != nil {
		t.Fatalf("item key blobs: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, wrapKeyBytes))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	sealer, err := secret.NewItemKeySealer(secret.ItemSealerConfig{
		Index: rig.Index, Blobs: view, Wrapper: wrapper, Namespaces: rig.Index, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("item sealer: %v", err)
	}

	scope, err := secret.NewScope(rig.Acme.Name, "unit-one")
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	ref, err := secret.NewItemRef(scope, secret.ItemKindPlan, "pln-slow")
	if err != nil {
		t.Fatalf("item ref: %v", err)
	}

	return func(ctx context.Context) (secret.PreparedItemKey, error) {
		return sealer.PrepareItemKey(ctx, ref, rig.Acme)
	}
}

// inBubble runs test in a synctest bubble with the clock of the bubble, which moves
// only when each goroutine waits. The process and the index use that clock too.
func inBubble(t *testing.T, test func(t *testing.T, now func() time.Time)) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) { test(t, time.Now) })
}

// TestPrepareStartsBeforeTheBlobWrite proves that the attempt and its deadline
// start before the blob write. A start after a slow write would let a commit come
// later than the attempt deadline after the write.
func TestPrepareStartsBeforeTheBlobWrite(t *testing.T) {
	t.Parallel()

	inBubble(t, func(t *testing.T, now func() time.Time) {
		t.Helper()

		before := now()

		p, err := slowPrepare(t, 10*time.Minute)(t.Context())
		if err != nil {
			t.Fatalf("prepare with a slow blob write: %v", err)
		}

		if !p.Started().Equal(before) {
			t.Errorf("start = %s, want the time before the blob write %s", p.Started(), before)
		}

		if want := before.Add(secret.ItemKeyAttemptDeadline); !p.Deadline().Equal(want) {
			t.Errorf("deadline = %s, want %s, which counts from before the blob write", p.Deadline(), want)
		}
	})
}

// TestPrepareEndsAtTheDeadline proves that the attempt deadline bounds a blob write
// that never returns, and that the end of the caller stays the end of the caller.
func TestPrepareEndsAtTheDeadline(t *testing.T) {
	t.Parallel()

	inBubble(t, func(t *testing.T, now func() time.Time) {
		t.Helper()

		// A write with no bound of its own ends here, so the test fails and does
		// not hang.
		ctx, cancel := context.WithTimeout(t.Context(), 2*secret.ItemKeyAttemptDeadline)
		defer cancel()

		before := now()

		_, err := slowPrepare(t, 0)(ctx)
		if !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
			t.Errorf("prepare with a blob write that never returns = %v, want ErrItemKeyAttemptExpired", err)
		}

		if end := before.Add(secret.ItemKeyAttemptDeadline); !now().Equal(end) {
			t.Errorf("the prepare ended at %s, want the attempt deadline %s", now(), end)
		}
	})

	inBubble(t, func(t *testing.T, _ func() time.Time) {
		t.Helper()

		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)

		_, err := slowPrepare(t, 0)(ctx)
		if !errors.Is(err, context.Canceled) || errors.Is(err, secret.ErrItemKeyAttemptExpired) {
			t.Errorf("prepare of a canceled call = %v, want context.Canceled only", err)
		}
	})
}
