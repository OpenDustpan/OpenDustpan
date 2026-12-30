package changeholdsvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type previewAccess struct {
	identity.AdminOnly
	deny identity.Action
}

func (a previewAccess) Authorize(
	_ context.Context,
	_ identity.Principal,
	action identity.Action,
	_ identity.Object,
) error {
	if action == a.deny {
		return identity.ErrDenied
	}
	return nil
}

type previewReader struct {
	calls int
	id    string
}

func (r *previewReader) ReleaseOpenings(
	_ context.Context,
	target changeholdsvc.PreviewTarget,
) ([]changeholdsvc.ReleaseOpening, error) {
	r.calls++
	if _, _, _, err := target.Resolve(); err != nil {
		return nil, err
	}
	return []changeholdsvc.ReleaseOpening{{Job: r.id, Reason: changehold.OpenRestored, OpenedAt: time.Unix(1, 0)}}, nil
}

func TestPreviewRequiresAllReadsAndReleaseAuthority(t *testing.T) {
	t.Parallel()
	for _, deny := range []identity.Action{identity.ActionNamespaceRead, identity.ActionUnitRead, identity.ActionJobRead, identity.ActionUnitWriteForced} {
		t.Run(string(deny), func(t *testing.T) {
			t.Parallel()
			var log logStore
			guard := changeholdsvc.ReleaseGuard{Authorizer: previewAccess{identity.AdminOnly{}, deny}, Audit: &log}
			in := releaseInput(t)
			var reader previewReader
			rows, err := guard.Preview(t.Context(), &reader, namespace.NewID(), &in)
			want := inventory.ErrUnitNotFound
			if deny == identity.ActionUnitWriteForced {
				want = identity.ErrDenied
			}
			if !errors.Is(err, want) || rows != nil || reader.calls != 0 {
				t.Fatalf("denied preview read %d times: %v", reader.calls, err)
			}
		})
	}
}

func TestPreviewRefusesAgentAndInvalidJob(t *testing.T) {
	t.Parallel()
	var log logStore
	guard := changeholdsvc.ReleaseGuard{Authorizer: previewAccess{identity.AdminOnly{}, ""}, Audit: &log}
	in := releaseInput(t)
	in.Principal.Kind = identity.KindService
	var reader previewReader
	reader.id = "job-a"
	if _, err := guard.Preview(
		t.Context(),
		&reader,
		namespace.NewID(),
		&in,
	); !errors.Is(err, identity.ErrDenied) ||
		reader.calls != 0 {
		t.Fatalf("service preview: %v", err)
	}
	in.Principal.Kind = identity.KindPerson
	reader.id = "job-hidden\njob-b"
	if rows, err := guard.Preview(
		t.Context(),
		&reader,
		namespace.NewID(),
		&in,
	); !errors.Is(err, changehold.ErrInvalid) ||
		rows != nil {
		t.Fatalf("invalid job: %v", err)
	}
}
