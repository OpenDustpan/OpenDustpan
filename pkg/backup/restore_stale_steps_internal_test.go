package backup

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

// countingCleanup is a fenceLive that counts the fenced drops of the areas.
type countingCleanup struct {
	fenceLive

	drops int
}

func (l *countingCleanup) CleanRestoreAreas(
	context.Context, durable.StepFence, RestoreID, time.Duration,
) ([]StagingArea, error) {
	l.drops++

	return nil, nil
}

// listedStore is a mapStore that lists its keys and counts its deletes.
type listedStore struct {
	*mapStore

	deletes int
}

func (s *listedStore) ListPage(context.Context, blob.PageRequest) (blob.Page, error) {
	page := blob.Page{Objects: nil, Next: ""}

	for key := range s.objects {
		page.Objects = append(page.Objects, blob.Object{Key: blob.Key(key), ModifiedAt: time.Time{}})
	}

	return page, nil
}

func (s *listedStore) Delete(ctx context.Context, key blob.Key) error {
	s.deletes++

	return s.mapStore.Delete(ctx, key)
}

// TestStepCleanupChecksTheClaimBeforeTheDeletes proves that the cleanup of a
// holder with a lost claim deletes no temporary key and drops no area, and
// that a live holder cleans up, also when the row of its restore ended.
func TestStepCleanupChecksTheClaimBeforeTheDeletes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		fence error
		want  error
		done  int
	}{
		{name: "lost claim", fence: durable.ErrClaimLost, want: durable.ErrClaimLost, done: 0},
		{name: "canceled", fence: durable.ErrCanceled, want: durable.ErrCanceled, done: 0},
		{name: "live claim", fence: nil, want: nil, done: 1},
		{name: "live claim of an ended row", fence: ErrRestoreNotRunning, want: nil, done: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := []string{}
			in := keyInput()
			live := &countingCleanup{
				RestoreLive: nil, log: &log, events: nil, eventErr: nil, fenceErr: tc.fence, onFence: nil,
				drops: 0,
			}
			blobs := &listedStore{mapStore: newMapStore(true, nil), deletes: 0}
			blobs.objects[tempKeyPrefix+"/"+in.ID.String()+"/2/key"] = []byte("temporary")

			svc := keyService(live)
			svc.blobs, svc.logger = blobs, slog.New(slog.DiscardHandler)

			fence := durable.StepFence{Operation: "op", Token: 1, Step: RestoreStepCleanup}

			var op durable.Operation

			_, err := svc.stepCleanup(t.Context(), durable.StepContext{Operation: op, Fence: fence}, in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("stepCleanup: err = %v, want %v", err, tc.want)
			}

			if blobs.deletes != tc.done || live.drops != tc.done {
				t.Fatalf("deletes = %d, drops = %d, want %d of each", blobs.deletes, live.drops, tc.done)
			}
		})
	}
}

// TestCheckStageClaimMapsTheRefusal proves that a lost claim stops the stage
// as a lost claim, and that a restore whose row ended stops it for good.
func TestCheckStageClaimMapsTheRefusal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		fence     error
		permanent bool
	}{
		{name: "live claim", fence: nil, permanent: false},
		{name: "lost claim", fence: durable.ErrClaimLost, permanent: false},
		{name: "ended row", fence: ErrRestoreNotRunning, permanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u := newLiveBlobSetup(true)
			u.live.fenceErr = tc.fence

			fence := durable.StepFence{Operation: "op", Token: 1, Step: RestoreStepStage}

			err := u.svc.checkStageClaim(t.Context(), fence, keyInput().ID)
			if !errors.Is(err, tc.fence) || isPermanentType(err) != tc.permanent {
				t.Fatalf("checkStageClaim: err = %v, want %v, permanent %v", err, tc.fence, tc.permanent)
			}
		})
	}
}

// isPermanentType reports whether err is the wrapper of durable.Permanent. The
// durable package does not export its check.
func isPermanentType(err error) bool {
	return reflect.TypeOf(err) == reflect.TypeOf(durable.Permanent(ErrRestoreNotRunning))
}
