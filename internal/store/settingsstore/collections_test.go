package settingsstore_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/settingsstore"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

func payments(id string) identity.Object {
	return identity.CollectionObject("acme", "payments").WithCollectionID(id)
}

func defaultsOf(c identity.Object, timing unitsettings.ApplyTiming, forbid bool) *unitsettings.CollectionDefaults {
	return &unitsettings.CollectionDefaults{
		Collection: c, ApplyTiming: timing, ForbidTimingOverride: forbid, Version: 0, UpdatedAt: time.Time{},
	}
}

// TestCollectionReadsFailClosedOnABadRow checks that a stored row that fails the checks
// gives an error for the collection and for its units, and never a default.
func TestCollectionReadsFailClosedOnABadRow(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]settingsstore.CollectionRow{
		"unknown timing":      collectionRow("later", false, 1),
		"forbid of no timing": collectionRow("", true, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx := newFake("stk-1", true, nil)
			tx.collection, tx.collectionRow = "col-1", &row

			_, err := settingsstore.ReadCollectionLevels(t.Context(), tx, payments("col-1"))
			if !errors.Is(err, unitsettings.ErrInvalid) {
				t.Errorf("ReadCollectionLevels = %v, want ErrInvalid", err)
			}

			if _, err := settingsstore.ReadLevels(t.Context(), tx, testUnit(t)); !errors.Is(
				err,
				unitsettings.ErrInvalid,
			) {
				t.Errorf("ReadLevels = %v, want ErrInvalid", err)
			}

			s := settingsOf(testUnit(t))
			if _, _, err := settingsstore.Write(t.Context(), tx, &s, 0, entry()); err == nil || tx.wrote != 0 {
				t.Errorf("Write of a unit = %v with %d writes, want an error and no write", err, tx.wrote)
			}
		})
	}
}

// TestWriteCollectionDefaultsRefuses sends hostile and stale input to the write of the
// collection defaults. No case may store a row.
func TestWriteCollectionDefaultsRefuses(t *testing.T) {
	t.Parallel()

	const timing = unitsettings.ApplyPostMerge

	for name, tc := range map[string]struct {
		in       *unitsettings.CollectionDefaults
		live     string
		expected int64
		want     error
	}{
		"unknown timing":       {defaultsOf(payments("col-1"), "later", false), "col-1", 0, unitsettings.ErrInvalid},
		"no stable ID":         {defaultsOf(payments(""), timing, false), "col-1", 0, unitsettings.ErrInvalid},
		"a unit":               {defaultsOf(testUnit(t), timing, false), "col-1", 0, unitsettings.ErrInvalid},
		"another live ID":      {defaultsOf(payments("col-1"), timing, false), "col-2", 0, unitsettings.ErrUnknownCollection},
		"no live collection":   {defaultsOf(payments("col-1"), timing, false), "", 0, unitsettings.ErrUnknownCollection},
		"version of no record": {defaultsOf(payments("col-1"), timing, false), "col-1", 4, unitsettings.ErrConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx := newFake("stk-1", true, nil)
			tx.collection = tc.live

			_, e, err := settingsstore.WriteCollectionDefaults(t.Context(), tx, tc.in, tc.expected, entry())
			if !errors.Is(err, tc.want) || e != nil || tx.wrote != 0 {
				t.Fatalf(
					"WriteCollectionDefaults = %v, %v with %d writes, want %v and no write",
					e,
					err,
					tx.wrote,
					tc.want,
				)
			}
		})
	}
}

// TestWriteCollectionDefaultsNeedsTheRow checks that a statement that matches no row
// gives a conflict and no audit entry.
func TestWriteCollectionDefaultsNeedsTheRow(t *testing.T) {
	t.Parallel()

	stored := collectionRow("post-merge", false, 1)

	for name, row := range map[string]*settingsstore.CollectionRow{"insert": nil, "update": &stored} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tx := newFake("stk-1", true, nil)
			tx.collection, tx.collectionRow, tx.refuses = "col-1", row, true

			var expected int64
			if row != nil {
				expected = row.Version
			}

			in := defaultsOf(payments("col-1"), unitsettings.ApplyPostMerge, true)

			_, e, err := settingsstore.WriteCollectionDefaults(t.Context(), tx, in, expected, entry())
			if !errors.Is(err, unitsettings.ErrConflict) || e != nil {
				t.Fatalf("WriteCollectionDefaults = %v, %v, want ErrConflict and no entry", e, err)
			}
		})
	}
}
