package changeholdsvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type deletedPreviewReader struct {
	*deletedFixture

	captured changeholdsvc.DeletedPreviewTarget
	consume  bool
}

func (r *deletedPreviewReader) DeletedReleaseOpenings(
	_ context.Context,
	g changeholdsvc.DeletedPreviewTarget,
) ([]changeholdsvc.ReleaseOpening, error) {
	r.captured = g
	if !r.consume {
		return nil, context.Canceled
	}
	checked, err := g.Take()
	if err != nil {
		return nil, err
	}
	if checked.Owner != r.ns.ID || checked.Fence != r.ns.Fence() || !checked.DeletedAt.Equal(r.entry.DeletedAt) ||
		checked.Unit.UnitID() != r.entry.UnitID {
		return nil, identity.ErrInvalidObject
	}
	return []changeholdsvc.ReleaseOpening{{Job: "job-old", OpenedAt: time.UnixMilli(1), Reason: "future-code"}}, nil
}

func TestDeletedPreviewGrantScope(t *testing.T) {
	t.Parallel()
	in := releaseInput(t)
	var r deletedPreviewReader
	r.deletedFixture = newDeletedFixture(&in)
	svc := changeholdsvc.NewDeletedReleaseService(changeholdsvc.ReleaseGuard{Authorizer: &r, Audit: &r.log}, &r)
	for _, ctx := range []context.Context{stack.WithJob(t.Context(), "job-a"), workspace.WithJob(t.Context(), "job-a")} {
		if _, err := svc.Preview(ctx, r.ns.ID, r.entry.DeletedAt, &in); !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("job preview: %v", err)
		}
	}
	for _, stamp := range []time.Time{{}, r.entry.DeletedAt.Add(time.Nanosecond)} {
		if _, err := svc.Preview(t.Context(), r.ns.ID, stamp, &in); !errors.Is(err, identity.ErrInvalidObject) {
			t.Fatalf("invalid timestamp: %v", err)
		}
	}
	if _, err := svc.Preview(t.Context(), r.ns.ID, r.entry.DeletedAt, &in); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed preview: %v", err)
	}
	if _, err := r.captured.Take(); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("grant survived callback")
	}
	r.consume = true
	rows, err := svc.Preview(t.Context(), r.ns.ID, r.entry.DeletedAt, &in)
	if err != nil || len(rows) != 1 || rows[0].Reason != changehold.PreviewUnknown {
		t.Fatalf("opaque reason: %v, %v", rows, err)
	}
	if _, again := r.captured.Take(); !errors.Is(again, identity.ErrDenied) {
		t.Fatal("single use grant replayed")
	}
}
