package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type uploadStore interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
	CreateUploadAttempt(ctx context.Context, fence namespace.Fence, a jobstore.UploadAttempt) error
	GetUploadAttempt(
		ctx context.Context,
		fence namespace.Fence,
		owner jobstore.UploadOwner,
	) (jobstore.UploadAttempt, error)
}

type uploadDomain interface {
	CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error)
	CreateUnit(ctx context.Context, fence namespace.Fence, tool, name string) (identity.Object, error)
}

// UploadFixture uses the real store and a trigger that fails after insertion.
type UploadFixture struct {
	Store      uploadStore
	Domain     uploadDomain
	RunSQL     func(string)
	FailInsert string
	Count      func() int
	AuditCount func() int
}

func (f UploadFixture) owner(t *testing.T, name namespace.Name, id string) (namespace.Fence, jobstore.UploadAttempt) {
	t.Helper()
	ctx := t.Context()
	fence, err := f.Domain.CreateNamespace(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := f.Store.GetNamespace(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	unit, err := f.Domain.CreateUnit(ctx, fence, "opentofu", "same-name")
	if err != nil {
		t.Fatal(err)
	}
	return fence, attempt(ns.ID, workspace.ID(unit.UnitID()), id)
}

func attempt(ns namespace.ID, unit workspace.ID, id string) jobstore.UploadAttempt {
	const createdAtMs = 1700000000000
	prefix := "namespaces/" + ns.String() + "/upload/" + id + "/"
	return jobstore.UploadAttempt{
		Owner:       jobstore.UploadOwner{NamespaceID: ns, WorkspaceID: unit, AttemptID: id},
		DisplayKey:  blob.Key(prefix + "plan-display"),
		ApplyKey:    blob.Key(prefix + "plan-apply"),
		CreatedAtMs: createdAtMs,
	}
}

func (f UploadFixture) checkAudit(t *testing.T, before int) {
	t.Helper()
	if got := f.AuditCount(); got != before {
		t.Fatalf("audit count = %d, want %d", got, before)
	}
}

func matchesRefusal(got, want error) bool {
	return errors.Is(got, want) && (want == nil || got.Error() == want.Error())
}

func (f UploadFixture) read(
	t *testing.T,
	fence namespace.Fence,
	owner jobstore.UploadOwner,
	want jobstore.UploadAttempt,
	refusal error,
) {
	t.Helper()
	defer f.checkAudit(t, f.AuditCount())
	got, err := f.Store.GetUploadAttempt(t.Context(), fence, owner)
	if !matchesRefusal(err, refusal) || got != want {
		t.Fatalf("lookup = %+v, %v; want %+v, %v", got, err, want, refusal)
	}
}

func (f UploadFixture) write(t *testing.T, fence namespace.Fence, a jobstore.UploadAttempt, refusal error) {
	t.Helper()
	defer f.checkAudit(t, f.AuditCount())
	before := f.Count()
	if err := f.Store.CreateUploadAttempt(t.Context(), fence, a); !matchesRefusal(err, refusal) {
		t.Fatalf("create = %v, want %v", err, refusal)
	}
	if refusal == nil {
		before++
	}
	if got := f.Count(); got != before {
		t.Fatalf("rows = %d, want %d", got, before)
	}
}

// CheckUploadAttempts checks both directions with distinct object keys.
func CheckUploadAttempts(t *testing.T, f UploadFixture) {
	t.Helper()
	var empty jobstore.UploadAttempt
	left, a := f.owner(t, "left", "upload-aaaaaaaaaaaaaaaaaaaa")
	right, b := f.owner(t, "right", "upload-bbbbbbbbbbbbbbbbbbbb")
	f.refuse(t, left, a, b)
	f.write(t, left, a, nil)
	f.write(t, right, b, nil)
	f.isolate(t, left, a, b)
	f.isolate(t, right, b, a)
	unit, err := f.Domain.CreateUnit(t.Context(), left, "opentofu", "other")
	if err != nil {
		t.Fatal(err)
	}
	other := attempt(a.Owner.NamespaceID, workspace.ID(unit.UnitID()), a.Owner.AttemptID)
	f.read(t, left, other.Owner, empty, jobstore.ErrUploadMissing)
	f.write(t, left, other, jobstore.ErrUploadTaken)
	f.write(t, right, attempt(b.Owner.NamespaceID, b.Owner.WorkspaceID, a.Owner.AttemptID), jobstore.ErrUploadTaken)
	f.RunSQL(f.FailInsert)
	c := attempt(a.Owner.NamespaceID, a.Owner.WorkspaceID, "upload-cccccccccccccccccccc")
	f.write(t, left, c, namespace.ErrUnavailable)
	f.read(t, left, c.Owner, empty, jobstore.ErrUploadMissing)
	f.read(t, left, a.Owner, a, nil)
	f.read(t, right, b.Owner, b, nil)
	f.RunSQL(
		"UPDATE plan_upload_attempts SET namespace_id = 'foreign-canary' WHERE attempt_id = 'upload-aaaaaaaaaaaaaaaaaaaa'",
	)
	f.read(t, left, a.Owner, empty, jobstore.ErrUploadMissing)
	f.RunSQL(
		"UPDATE plan_upload_attempts SET display_key = 'foreign-canary' WHERE attempt_id = 'upload-bbbbbbbbbbbbbbbbbbbb'",
	)
	f.read(t, right, b.Owner, empty, jobstore.ErrInvalidUpload)
	f.denyBeforeLookup(t, left, a, b)
}

func (f UploadFixture) denyBeforeLookup(t *testing.T, fence namespace.Fence, a, b jobstore.UploadAttempt) {
	t.Helper()
	f.RunSQL("ALTER TABLE plan_upload_attempts RENAME TO inaccessible_attempts")
	var empty jobstore.UploadAttempt
	f.read(t, fence, a.Owner, empty, namespace.ErrUnavailable)
	stale := fence
	stale.FailoverVersion++
	f.read(t, stale, a.Owner, empty, namespace.ErrFenced)
	f.read(t, fence, b.Owner, empty, workspace.ErrNotFound)
	wrong := a.Owner
	wrong.NamespaceID = b.Owner.NamespaceID
	f.read(t, fence, wrong, empty, workspace.ErrNotFound)
	wrong = a.Owner
	wrong.WorkspaceID = b.Owner.WorkspaceID
	f.read(t, fence, wrong, empty, workspace.ErrNotFound)
	wrong = a.Owner
	wrong.AttemptID = "../canary"
	f.read(t, fence, wrong, empty, jobstore.ErrInvalidUpload)
	f.RunSQL("UPDATE workspaces SET deleted_at_ms = 1700000000001")
	f.read(t, fence, a.Owner, empty, workspace.ErrNotFound)
}

func (f UploadFixture) isolate(t *testing.T, fence namespace.Fence, a, b jobstore.UploadAttempt) {
	t.Helper()
	var empty jobstore.UploadAttempt
	other := a.Owner
	other.AttemptID = b.Owner.AttemptID
	f.read(t, fence, other, empty, jobstore.ErrUploadMissing)
	duplicate := a
	duplicate.CreatedAtMs++
	f.write(t, fence, duplicate, jobstore.ErrUploadTaken)
	f.read(t, fence, a.Owner, a, nil)
	stale := fence
	stale.FailoverVersion++
	f.read(t, stale, a.Owner, empty, namespace.ErrFenced)
}

func (f UploadFixture) refuse(t *testing.T, fence namespace.Fence, a, b jobstore.UploadAttempt) {
	t.Helper()
	stale := fence
	stale.FailoverVersion++
	f.write(t, stale, a, namespace.ErrFenced)
	var empty jobstore.UploadAttempt
	wrong := a
	wrong.Owner.WorkspaceID = b.Owner.WorkspaceID
	f.write(t, fence, wrong, workspace.ErrNotFound)
	f.read(t, fence, wrong.Owner, empty, workspace.ErrNotFound)
	f.write(t, fence, b, workspace.ErrNotFound)
	f.write(t, fence, attempt(b.Owner.NamespaceID, a.Owner.WorkspaceID, a.Owner.AttemptID), workspace.ErrNotFound)
	f.write(t, fence, attempt("bad", a.Owner.WorkspaceID, a.Owner.AttemptID), jobstore.ErrInvalidUpload)
	f.write(t, fence, attempt(a.Owner.NamespaceID, "", a.Owner.AttemptID), jobstore.ErrInvalidUpload)
	for _, change := range []func(*jobstore.UploadAttempt){
		func(v *jobstore.UploadAttempt) { v.ApplyKey = b.ApplyKey },
		func(v *jobstore.UploadAttempt) { v.DisplayKey = b.DisplayKey },
		func(v *jobstore.UploadAttempt) { *v = attempt(a.Owner.NamespaceID, a.Owner.WorkspaceID, "../canary") },
		func(v *jobstore.UploadAttempt) { v.CreatedAtMs = 0 },
	} {
		bad := a
		change(&bad)
		f.write(t, fence, bad, jobstore.ErrInvalidUpload)
	}
}
