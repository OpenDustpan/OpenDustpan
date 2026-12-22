package jobstore

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// JobOfKey implements job.Store.
func (s *Store) JobOfKey(ctx context.Context, ns namespace.Name, key string) (job.Job, bool, error) {
	if key == "" {
		return noJob(), false, nil
	}

	var (
		out   job.Job
		found bool
	)

	err := s.run.Read(ctx, func(tx Tx) error {
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		row, ok, err := tx.JobByKey(ctx, ns, key)
		if err != nil || !ok {
			return err
		}

		first, err := jobOf(&row)
		if err != nil {
			return err
		}

		expired, err := s.keep.Expired(first.CreatedAt, now)
		if err != nil {
			return fmt.Errorf("check the retention of the key of job %s: %w", first.ID, err)
		}

		if !expired {
			out, found = first, true
		}

		return nil
	})
	if err != nil {
		return noJob(), false, err
	}

	return out, found, nil
}

// CreateWithSource implements job.Store.
func (s *Store) CreateWithSource(ctx context.Context, w *job.SourceWrite) (job.Job, bool, error) {
	r := sourceRequest(w)

	// Defense in depth: the service checks the commit, and the snapshot rules
	// check the request again. This check stays so that a job never starts with
	// a fetch that cannot run.
	if err := r.ValidateStored(); err != nil {
		return noJob(), false, fmt.Errorf("%w: the code location of job %s has no fetch: %w", job.ErrInvalid, w.Job.ID,
			err)
	}

	return s.createJob(ctx, &createRequest{
		job: w.Job, dispatch: w.Dispatch, fetch: &r, fence: w.Fence, entries: w.Entries,
	})
}

// sourceRequest returns the request of the source snapshot of the job of w. The length of
// the commit ID gives the object format.
func sourceRequest(w *job.SourceWrite) source.Request {
	loc := &w.Job.Spec.Location

	format := source.FormatSHA1
	if source.ValidCommit(source.FormatSHA256, loc.Revision) {
		format = source.FormatSHA256
	}

	return source.Request{
		Namespace: w.Fence.Namespace, Connection: loc.Connection, Repository: loc.Repository, Commit: loc.Revision,
		Format: format, Filter: w.Filter,
	}
}

// startSource links the job of req to its source snapshot, and starts the fetch
// of a snapshot that it made. It locks the row of the snapshot before the row
// of the operation, as every other writer of the two does.
func startSource(ctx context.Context, tx Tx, req *createRequest) error {
	if req.fetch == nil {
		return nil
	}

	id := req.job.ID

	snapshot, created, err := tx.BeginSource(ctx, req.fetch, id, req.fence)

	switch {
	case errors.Is(err, source.ErrConflict):
		return fmt.Errorf("%w: other starts and fetches changed the snapshot of the commit: start the job again",
			job.ErrSourceUnavailable)
	case err != nil:
		return fmt.Errorf("begin the source snapshot of job %s: %w", id, err)
	case !created:
		// Defense in depth: the key of the operation is the ID of the snapshot, so
		// a second start of it would find the first. This case stays so that a job
		// on a snapshot of another job never writes a fetch.
		return nil
	}

	input, err := source.FetchInput{NamespaceID: snapshot.NamespaceID, Snapshot: snapshot.ID, Job: string(id)}.Encode()
	if err != nil {
		return fmt.Errorf("fetch of the source of job %s: %w", id, err)
	}

	_, err = tx.StartOperation(ctx, &durable.StartRequest{
		Key: source.FetchKey(snapshot.ID), Kind: source.KindFetch, Version: source.FetchVersion, Input: input,
	})
	if err != nil {
		return fmt.Errorf("start the fetch of the source of job %s: %w", id, err)
	}

	return nil
}

// withoutResolved returns s with no commit when the server resolved the commit
// from the ref. Two starts with one key at the same time can resolve one ref to
// two commits: they are one request, and the hash of the request decides.
func withoutResolved(s *job.Spec) (job.Spec, error) {
	if !s.RevisionSource().Resolved() {
		return *s, nil
	}

	out, err := s.WithRevisionSource(job.RevisionNone)
	out.Location.Revision = ""

	return out, err
}
