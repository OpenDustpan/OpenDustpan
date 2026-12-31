package filesetstest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// redactorFixture is an adapter seen as the fixture of the suite of
// history.Redactor.
type redactorFixture struct {
	Backend

	w *world
	n int
}

// RunRedactor runs the suite of history.Redactor for file sets. A file set is
// old when its tar file is stored, and it runs until then.
func RunRedactor(t *testing.T, newFixture Factory) {
	t.Helper()

	situations := []historytest.Situation{historytest.SituationOld, historytest.SituationRunning}

	historytest.RunRedactor(t, situations, func(t *testing.T) historytest.RedactorFixture {
		t.Helper()

		f := newFixture(t)
		w := &world{
			Store: f.Store, b: f.Backend, blobs: nil, vault: nil, purger: nil, refused: &refusals{n: 0},
			sealer: nil,
			acme:   newNamespace("acme"), other: newNamespace("other"),
		}
		w.build(t)

		return &redactorFixture{Backend: f.Backend, w: w, n: 0}
	})
}

// Redact implements history.Redactor.
func (f *redactorFixture) Redact(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, fence namespace.Fence,
) (history.Redaction, error) {
	return f.w.vault.Redact(ctx, r, targets, e, fence)
}

// Seed implements historytest.RedactorFixture.
func (f *redactorFixture) Seed(
	t *testing.T, unit history.Unit, s historytest.Situation, fence namespace.Fence,
) history.ItemRef {
	t.Helper()

	ns, err := f.GetNamespace(t.Context(), unit.Namespace)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	f.w.acme = ns
	unit.Tool = tofu

	if f.n == 0 {
		seedWorkspace(t, f.Backend, ns, workspace.ID(unit.ID))
	}

	f.n++
	u := convert(t, "n = "+strconv.Itoa(f.n))

	if s != historytest.SituationRunning {
		return f.w.mustPut(t, unit, u).Ref.Item()
	}

	r := f.w.reserve(t)
	r.Ref = f.w.ref(unit.ID, u.set.Digest()[len("sha256:"):])
	r.Key = preparedKey(t, r.Ref)

	rec, err := f.w.Reserve(t.Context(), r, fence)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}

	return rec.Ref.Item()
}

// AuditEntries implements historytest.RedactorFixture. The suite writes at most
// one entry.
func (f *redactorFixture) AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error) {
	listing, err := f.List(ctx, ns, audit.Page{Size: 10, Before: 0})
	if err != nil {
		return nil, fmt.Errorf("list audit entries: %w", err)
	}

	return listing.Entries, nil
}

// Mark implements historytest.RedactorFixture. The store marks a file set with
// the time, and the redaction log holds the ID.
func (f *redactorFixture) Mark(ctx context.Context, item history.ItemRef) (history.RedactionID, error) {
	ref, err := filesets.RefOf(item)
	if err != nil {
		return "", fmt.Errorf("file set of item: %w", err)
	}

	rec, err := f.w.Get(ctx, ref)
	if errors.Is(err, filesets.ErrNotFound) || (err == nil && rec.RedactedAt.IsZero()) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read file set: %w", err)
	}

	red, err := f.RedactionOf(ctx, item)
	if err != nil {
		return "", fmt.Errorf("redaction of file set: %w", err)
	}

	return red.ID, nil
}
