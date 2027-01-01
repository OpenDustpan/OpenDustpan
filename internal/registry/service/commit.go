package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The wait of a publish for a delete of the same content.
const (
	// publishWait bounds the wait. A delete of one blob takes less than this
	// time in the normal case. After it the publish answers
	// registry.ErrBlobDeleting, so that no request waits for a slow blob store.
	publishWait = 5 * time.Second
	// publishPoll is the time between two tries.
	publishPoll = 100 * time.Millisecond
)

// commit copies the staged files to their content keys and stores rel. Each
// publish of the registry goes through it. It holds the content blobs from
// before the first look at a content key until the store has the release, so
// the registry sweep never deletes a blob that this publish found or wrote.
func (s *Service) commit(
	ctx context.Context, c *Caller, p publishing, files []measured, rel registry.Release,
) (registry.Release, error) {
	hold, err := registry.NewBlobHold(rel.FileHashes())
	if err != nil {
		return registry.Release{}, fmt.Errorf("hold the files of the release: %w", err)
	}

	if holdErr := s.holdBlobs(ctx, p.rec, hold); holdErr != nil {
		return registry.Release{}, holdErr
	}

	if moveErr := s.move(ctx, p.view, p.rec.ID, files); moveErr != nil {
		s.releaseBlobs(ctx, p.rec, hold)

		return registry.Release{}, moveErr
	}

	stored, err := s.record(ctx, c, p, hold, rel)
	if err != nil {
		s.releaseBlobs(ctx, p.rec, hold)

		return registry.Release{}, err
	}

	return stored, nil
}

// holdBlobs takes hold. While the registry sweep deletes a blob of the same
// content, it tries again until s.publishWait passed.
func (s *Service) holdBlobs(ctx context.Context, rec namespace.Namespace, hold registry.BlobHold) error {
	end := time.NewTimer(s.publishWait)
	defer end.Stop()

	for {
		err := s.store.HoldBlobs(ctx, hold, rec.Fence())
		if err == nil {
			return nil
		}

		if !errors.Is(err, registry.ErrBlobDeleting) {
			return fmt.Errorf("hold the files of the release: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("hold the files of the release: %w", ctx.Err())
		case <-end.C:
			// The client reads this text, so it holds the sentinel alone.
			return registry.ErrBlobDeleting
		case <-time.After(publishPoll):
		}
	}
}

// releaseBlobs ends hold after a failed publish, with a context that outlives
// the request. A failed release only keeps the blobs from the sweep until the
// hold ends by itself.
func (s *Service) releaseBlobs(ctx context.Context, rec namespace.Namespace, hold registry.BlobHold) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	if err := s.store.ReleaseBlobs(cleanup, hold, rec.Fence()); err != nil {
		s.logger.WarnContext(ctx, "the hold on the files of a failed publish did not end: it ends by itself",
			slog.String("hold", hold.Holder()), slog.Duration("after", registry.PublishHoldTTL), slog.Any("cause", err))
	}
}

// sendAgain reports whether the same publish request can succeed later. The
// service then keeps the staged files, so that the client does not upload them
// again. A file that no publish uses goes away after registry.UnusedFileAge.
func sendAgain(err error) bool {
	return errors.Is(err, registry.ErrBlobDeleting) || errors.Is(err, registry.ErrHoldEnded)
}
