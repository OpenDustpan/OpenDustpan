package filesetstest

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
)

// A read of the tar file would panic. The item key of the target is gone.
type noTar struct{ blob.Store }

func redactListsCopies(t *testing.T, w *world) {
	t.Helper()
	unit := w.unit(unitOne)
	put := func(version string) filesets.Record {
		return w.mustPut(t, unit, convertAs(t, planSecret, version))
	}
	target := put("one")
	a, b := put("two"), put("three")
	w.mustPut(t, unit, convertAs(t, "different", "four"))
	w.mustPut(t, w.unit(unitTwo), convertAs(t, planSecret, "five"))
	old := put("old")
	_, err := w.vault.Redact(t.Context(), w.redaction(t, old), nil, redactEntry(old), w.acme.Fence())
	if err != nil {
		t.Fatal(err)
	}
	w.mustReserve(t)
	damaged := put("damaged")
	damaged.Manifest = []byte("damaged")
	v := w.vaultOver(t, noTar{Store: nil}, changedCandidate{Store: w.Store, from: damaged.Ref, to: damaged})
	stored, copies, err := v.RedactAndListCopies(
		t.Context(),
		w.redaction(t, target),
		nil,
		redactEntry(target),
		w.acme.Fence(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Item != target.Ref.Item() || len(copies.Matches) != 2 || !slices.Contains(copies.Matches, a.Ref) ||
		!slices.Contains(copies.Matches, b.Ref) ||
		!slices.Equal(copies.Unreadable, []filesets.Ref{damaged.Ref}) {
		t.Fatal("want two copies and one unreadable manifest")
	}
	_, err = w.read(t.Context(), target.Ref)
	wantErr(t, "redacted target", err, history.ErrRedacted)
}

type changedCandidate struct {
	filesets.Store

	from filesets.Ref
	to   filesets.Record
}

func (s changedCandidate) NextUnredacted(
	ctx context.Context,
	u history.Unit,
	after string,
) (filesets.Record, bool, error) {
	rec, ok, err := s.Store.NextUnredacted(ctx, u, after)
	if ok && rec.Ref == s.from {
		rec = s.to
	}
	return rec, ok, err
}

func redactForeignManifest(t *testing.T, w *world) {
	t.Helper()
	target := w.mustPut(t, w.unit(unitOne), convertAs(t, planSecret, "one"))
	u := convertAs(t, planSecret, "two")
	local := w.mustPut(t, w.unit(unitOne), u)
	foreign := w.mustPut(t, w.unit(unitTwo), u)
	v := w.vaultOver(t, w.blobs, changedCandidate{Store: w.Store, from: local.Ref, to: foreign})
	_, _, err := v.RedactAndListCopies(t.Context(), w.redaction(t, target), nil, redactEntry(target), w.acme.Fence())
	wantErr(t, "foreign manifest", err, filesets.ErrCorrupt)
}

func nextUnredacted(t *testing.T, w *world) {
	t.Helper()
	unit := w.unit(unitOne)
	_, _, err := w.NextUnredacted(t.Context(), history.Unit{Namespace: "", Tool: tofu, ID: unitOne}, "")
	wantErr(t, "invalid unit", err, filesets.ErrInvalid)
	_, _, err = w.NextUnredacted(t.Context(), unit, "invalid")
	wantErr(t, "invalid cursor", err, filesets.ErrInvalid)
	w.mustReserve(t)
	w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))
	other := unit
	other.Namespace = w.other.Name
	stack := unit
	stack.Tool = "pulumi"
	for _, u := range []history.Unit{unit, other, stack} {
		if _, ok, err := w.NextUnredacted(t.Context(), u, ""); err != nil || ok {
			t.Fatalf("unexpected candidate: found %t, error %v", ok, err)
		}
	}
}

func redactDamagedTarget(t *testing.T, w *world) {
	t.Helper()
	target := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	target.Manifest = []byte("damaged")
	v := w.vaultOver(t, w.blobs, getStore{Store: w.Store, rec: target})
	_, copies, err := v.RedactAndListCopies(
		t.Context(),
		w.redaction(t, target),
		nil,
		redactEntry(target),
		w.acme.Fence(),
	)
	if err != nil || !slices.Equal(copies.Unreadable, []filesets.Ref{target.Ref}) {
		t.Fatalf("want the unreadable target, error %v", err)
	}
}

func redactForeignTarget(t *testing.T, w *world) {
	t.Helper()
	target := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	foreign := target
	foreign.Ref.Unit = w.unit(unitTwo)
	v := w.vaultOver(t, w.blobs, getStore{Store: w.Store, rec: foreign})
	stored, _, err := v.RedactAndListCopies(
		t.Context(),
		w.redaction(t, target),
		nil,
		redactEntry(target),
		w.acme.Fence(),
	)
	wantErr(t, "foreign target", err, filesets.ErrCorrupt)
	if stored.Item != target.Ref.Item() {
		t.Fatal("missing redaction after scan failure")
	}
}
