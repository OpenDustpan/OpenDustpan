package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// blockedStore keeps no entry before release is closed. started gets one value
// for each write that began.
type blockedStore struct {
	*recordingServerStore

	started chan struct{}
	release chan struct{}
}

func newBlockedStore() *blockedStore {
	return &blockedStore{
		recordingServerStore: newRecordingStore(nil), started: make(chan struct{}, 1), release: make(chan struct{}),
	}
}

// AppendServer implements audit.ServerStore.
func (s *blockedStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}

	select {
	case <-s.release:
	case <-ctx.Done():
		return audit.Entry{}, fmt.Errorf("append: %w", ctx.Err())
	}

	return s.recordingServerStore.AppendServer(ctx, e)
}

// refuseWith sends one refusal through d.
func refuseWith(t *testing.T, d tokenRefusalAudit, reason accesstoken.Reason, tokenID string) {
	t.Helper()

	d.next = answerAuthenticator{err: &accesstoken.RefusalError{Reason: reason, TokenID: tokenID}}
	if _, err := d.AuthenticateToken(refusalCtx(t), guess()); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("err = %v, want ErrUnauthenticated", err)
	}
}

// TestRefusalAnswersBeforeItsEntry refuses each kind of value while the audit log
// keeps no entry. Each answer must come at once: an answer that waits for the
// entry of a stored token would tell by its time that a secret was once real.
// Write in the request and this test does not end.
func TestRefusalAnswersBeforeItsEntry(t *testing.T) {
	t.Parallel()

	for name, tokenID := range map[string]string{"unknown value": "", "stored token": "tok-1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newBlockedStore()
			rig := newRefusalRig(nil, store.recordingServerStore)
			rig.decorator.store = store

			// The first refusal, a repeated one, and one behind a write.
			for range 3 {
				refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, tokenID)
			}

			<-store.started

			if n := len(store.got()); n != 0 {
				t.Fatalf("%d entries before the release, want none", n)
			}

			close(store.release)

			if n := len(rig.got()); n != 1 {
				t.Fatalf("%d entries, want 1 for one window", n)
			}
		})
	}
}

// TestFloodNeverTakesTheRoomOfAStoredToken fills the lane of the unknown values
// while the audit log is slow. The refusal of a stored token still gets its
// entry, and an entry gives the number of the values that found no room.
func TestFloodNeverTakesTheRoomOfAStoredToken(t *testing.T) {
	t.Parallel()

	const flood = maxQueuedRefusals + 500

	store := newBlockedStore()
	rig := newRefusalRig(nil, store.recordingServerStore)
	rig.decorator.store = store

	refuseWith(t, rig.decorator, accesstoken.ReasonUnknown, "")
	<-store.started

	for range flood {
		refuseWith(t, rig.decorator, accesstoken.ReasonUnknown, "")
	}

	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-1")
	close(store.release)

	entries := rig.got()
	if len(entries) != 3 || entries[1].TokenID != "tok-1" {
		t.Fatalf("entries = %+v, want the first value, the stored token and the lost count", entries)
	}

	const want = "500 refusals of unknown values were not recorded one by one: the audit log was too slow"
	if entries[2].Reason != want || entries[2].Validate() != nil {
		t.Fatalf("entry = %+v, want the reason %q", entries[2], want)
	}

	rig.decorator.flush(t.Context())

	if got := standsFor(t, rig.got()); got != flood+2 {
		t.Fatalf("the entries stand for %d refusals, want %d", got, flood+2)
	}
}

// TestLostCountSurvivesAFailedWrite proves that a count of lost refusals whose
// entry the store did not keep goes out later.
func TestLostCountSurvivesAFailedWrite(t *testing.T) {
	t.Parallel()

	rig := newRefusalRig(nil, newRecordingStore(errAuditDown))
	rig.decorator.queue.lost[namedLane] = 7
	rig.decorator.flush(t.Context())

	if got := rig.decorator.queue.unwritten(); got != 7 {
		t.Fatalf("%d refusals without an entry, want 7", got)
	}

	rig.store.err = nil
	rig.decorator.flush(t.Context())

	if got := standsFor(t, rig.got()); got != 7 {
		t.Fatalf("the entries stand for %d refusals, want 7", got)
	}
}

// endingStore ends the context of a flush at its write number after.
type endingStore struct {
	*recordingServerStore

	writes atomic.Int64
	after  int64
	end    context.CancelFunc
}

// AppendServer implements audit.ServerStore.
func (s *endingStore) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if s.writes.Add(1) == s.after {
		s.end()
	}

	return s.recordingServerStore.AppendServer(ctx, e)
}

// TestFlushEndsWithItsContext flushes 200 counts, and the context ends at the
// fifth write. The flush stops there, and the log gives the number of the
// refusals that have no entry.
func TestFlushEndsWithItsContext(t *testing.T) {
	t.Parallel()

	const (
		tokens = 200
		writes = 5
	)

	r := newLimitRig(newRecordingStore(nil))

	for i := range tokens {
		for range 2 {
			r.refuse(t, "192.0.2.9", accesstoken.ReasonRevoked, fmt.Sprintf("tok-%d", i))
		}
	}

	r.got()

	var logs lockedBuffer

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r.decorator.store = &endingStore{
		recordingServerStore: r.store, writes: atomic.Int64{}, after: writes, end: cancel,
	}
	r.decorator.logger = slog.New(slog.NewTextHandler(&logs, nil))
	r.decorator.flush(ctx)

	if written := standsFor(t, r.got()) - tokens; written != writes {
		t.Fatalf("the flush wrote %d counts, want %d", written, writes)
	}

	if want := fmt.Sprintf("refusals=%d", tokens-writes); !strings.Contains(logs.String(), want) {
		t.Fatalf("log = %q, want %q", logs.String(), want)
	}
}

// TestFlushOfABlockedQueueEndsWithItsContext flushes while a write does not end.
func TestFlushOfABlockedQueueEndsWithItsContext(t *testing.T) {
	t.Parallel()

	store := newBlockedStore()
	rig := newRefusalRig(nil, store.recordingServerStore)
	rig.decorator.store = store

	refuseWith(t, rig.decorator, accesstoken.ReasonRevoked, "tok-1")
	<-store.started

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	rig.decorator.flush(ctx)
	close(store.release)

	if n := len(rig.got()); n != 1 {
		t.Fatalf("%d entries, want the entry of the write that ran", n)
	}
}
