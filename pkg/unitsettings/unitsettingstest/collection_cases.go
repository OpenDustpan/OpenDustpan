package unitsettingstest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

func collectionCases() []suiteCase {
	return []suiteCase{
		{name: "collection defaults that nobody set are empty at version 0", test: testCollectionEmpty},
		{name: "set collection defaults stores each value with its audit entry", test: testCollectionSet},
		{name: "set collection defaults with a wrong version returns conflict", test: testCollectionConflict},
		{name: "set equal collection defaults changes nothing", test: testCollectionNoChange},
		{name: "set collection defaults that are not valid returns invalid", test: testCollectionInvalid},
		{name: "a collection with another ID or name is unknown", test: testCollectionUnknown},
		{name: "set collection defaults needs the current fence of its namespace", test: testCollectionFence},
		{name: "set collection defaults that the namespace forbids returns forbidden", test: testCollectionForbidden},
		{name: "put of a timing that the collection forbids returns forbidden", test: testCollectionForbidsUnit},
		{name: "a unit in no collection has only the levels of the namespace", test: testLevelsNoCollection},
		{name: "a move resolves the new collection and keeps the record", test: testCollectionMove},
		{name: "the delete of a collection removes its defaults", test: testCollectionDelete},
		{name: "collection defaults with a completion store the answer", test: testCompletionCollection},
		{name: "collection defaults with a lost record change nothing", test: testCompletionCollectionLost},
	}
}

// noCollection returns the collection level of a unit that is in no collection.
func noCollection() unitsettings.CollectionDefaults {
	var none identity.Object

	return unitsettings.CollectionDefaults{
		Collection: none, ApplyTiming: "", ForbidTimingOverride: false, Version: 0, UpdatedAt: time.Time{},
	}
}

// collectionTiming returns the unit defaults of c with an apply timing.
func collectionTiming(
	c identity.Object, timing unitsettings.ApplyTiming, forbid bool,
) *unitsettings.CollectionDefaults {
	d := noCollection()
	d.Collection, d.ApplyTiming, d.ForbidTimingOverride = c, timing, forbid

	return &d
}

func trySetCollection(
	t *testing.T, h Harness, d *unitsettings.CollectionDefaults, expected int64, fence namespace.Fence,
) (unitsettings.Levels, error) {
	t.Helper()

	return h.Store.SetCollectionDefaults(t.Context(), d, expected, fence, auditEntry(fence.Namespace))
}

func setCollection(
	t *testing.T, h Harness, d *unitsettings.CollectionDefaults, expected int64, fence namespace.Fence,
) unitsettings.Levels {
	t.Helper()

	levels, err := trySetCollection(t, h, d, expected, fence)
	if err != nil {
		t.Fatalf("SetCollectionDefaults at version %d: %v", expected, err)
	}

	return levels
}

func collectionLevels(t *testing.T, h Harness, c identity.Object) unitsettings.Levels {
	t.Helper()

	levels, err := h.Store.CollectionLevels(t.Context(), c)
	if err != nil {
		t.Fatalf("CollectionLevels: %v", err)
	}

	return levels
}

// wantCollection fails the test unless got holds the values of want at version.
func wantCollection(
	t *testing.T, got, want *unitsettings.CollectionDefaults, version int64,
) {
	t.Helper()

	if !unitsettings.SameCollectionDefaults(got, want) || got.Version != version {
		t.Fatalf("collection defaults = %+v, want the values of %+v at version %d", got, want, version)
	}
}

func testCollectionEmpty(t *testing.T, h Harness) {
	t.Helper()

	h.Namespace(t, "acme")
	c := h.Collection(t, "acme", "payments")

	levels := collectionLevels(t, h, c)
	wantCollection(t, &levels.Collection, collectionTiming(levels.Collection.Collection, "", false), 0)

	if levels.Namespace.Namespace != "acme" || levels.Collection.Collection.CollectionID() != c.CollectionID() {
		t.Fatalf("CollectionLevels = %+v, want the levels of %s", levels, c)
	}
}

func testCollectionSet(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	c, other := h.Collection(t, "acme", "payments"), h.Collection(t, "acme", "search")
	before := len(h.Audit(t, "acme"))

	// The first write inserts and the second one updates.
	setCollection(t, h, collectionTiming(c, unitsettings.ApplyPostMerge, false), 0, fence)
	written := setCollection(t, h, collectionTiming(c, unitsettings.ApplyPostMerge, true), 1, fence)
	wantCollection(
		t,
		&written.Collection,
		collectionTiming(written.Collection.Collection, unitsettings.ApplyPostMerge, true),
		auditPair,
	)

	read := collectionLevels(t, h, c)
	wantCollection(
		t,
		&read.Collection,
		collectionTiming(read.Collection.Collection, unitsettings.ApplyPostMerge, true),
		auditPair,
	)

	if !read.Collection.UpdatedAt.Equal(writeTime()) {
		t.Fatalf("time of the write = %v, want %v", read.Collection.UpdatedAt, writeTime())
	}

	untouched := collectionLevels(t, h, other)
	wantCollection(t, &untouched.Collection, collectionTiming(untouched.Collection.Collection, "", false), 0)

	entries := h.Audit(t, "acme")[before:]
	if len(entries) != auditPair {
		t.Fatalf("audit entries = %+v, want 2", entries)
	}

	last := entries[1]
	if last.Action != unitsettings.AuditActionCollectionDefaultsChanged || last.ObjectID != c.CollectionID() ||
		len(last.Changes) != 1 || last.Changes[0].Key != "applyTiming.allowOverride" {
		t.Fatalf("audit entry = %+v, want the override flag of the collection alone", last)
	}
}

func testCollectionConflict(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	c := h.Collection(t, "acme", "payments")
	d := collectionTiming(c, unitsettings.ApplyPostMerge, false)

	if _, err := trySetCollection(t, h, d, 1, fence); !errors.Is(err, unitsettings.ErrConflict) {
		t.Fatalf("SetCollectionDefaults at version 1 with no row = %v, want ErrConflict", err)
	}

	setCollection(t, h, d, 0, fence)

	d.ForbidTimingOverride = true
	if _, err := trySetCollection(t, h, d, 0, fence); !errors.Is(err, unitsettings.ErrConflict) {
		t.Fatalf("SetCollectionDefaults at version 0 over a row = %v, want ErrConflict", err)
	}

	read := collectionLevels(t, h, c)
	wantCollection(
		t,
		&read.Collection,
		collectionTiming(read.Collection.Collection, unitsettings.ApplyPostMerge, false),
		1,
	)
}

func testCollectionNoChange(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	d := collectionTiming(h.Collection(t, "acme", "payments"), unitsettings.ApplyPostMerge, true)
	setCollection(t, h, d, 0, fence)

	before := len(h.Audit(t, "acme"))

	again := setCollection(t, h, d, 1, fence)
	wantCollection(
		t,
		&again.Collection,
		collectionTiming(again.Collection.Collection, unitsettings.ApplyPostMerge, true),
		1,
	)

	if got := len(h.Audit(t, "acme")); got != before {
		t.Fatalf("audit entries = %d, want %d: the write changed nothing", got, before)
	}
}

func testCollectionInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	c := h.Collection(t, "acme", "payments")
	unit := h.Unit(t, "acme", "pulumi", "web/prod")

	for name, d := range map[string]*unitsettings.CollectionDefaults{
		"unknown timing":        collectionTiming(c, "later", false),
		"forbid of no timing":   collectionTiming(c, "", true),
		"collection with no ID": collectionTiming(identity.CollectionObject("acme", "payments"), "post-merge", false),
		"unit":                  collectionTiming(unit, "post-merge", false),
		"namespace":             collectionTiming(identity.NamespaceObject("acme"), "post-merge", false),
	} {
		if _, err := trySetCollection(t, h, d, 0, fence); !errors.Is(err, unitsettings.ErrInvalid) {
			t.Errorf("SetCollectionDefaults with %s = %v, want ErrInvalid", name, err)
		}
	}

	noID := identity.CollectionObject("acme", "payments")
	if _, err := h.Store.CollectionLevels(t.Context(), noID); !errors.Is(err, unitsettings.ErrInvalid) {
		t.Errorf("CollectionLevels of a reference with no ID = %v, want ErrInvalid", err)
	}
}

func testCollectionUnknown(t *testing.T, h Harness) {
	t.Helper()

	fence, betaFence := h.Namespace(t, "acme"), h.Namespace(t, "beta")
	c, other := h.Collection(t, "acme", "payments"), h.Collection(t, "acme", "search")

	for name, tc := range map[string]*struct {
		c     identity.Object
		fence namespace.Fence
	}{
		"the ID of another collection": {c.WithCollectionID(other.CollectionID()), fence},
		"an ID that does not exist":    {c.WithCollectionID("col-absent"), fence},
		"a name that does not exist": {
			identity.CollectionObject("acme", "absent").WithCollectionID(c.CollectionID()), fence,
		},
		"another namespace": {
			identity.CollectionObject("beta", "payments").WithCollectionID(c.CollectionID()), betaFence,
		},
	} {
		_, err := trySetCollection(t, h, collectionTiming(tc.c, unitsettings.ApplyPostMerge, false), 0, tc.fence)
		if !errors.Is(err, unitsettings.ErrUnknownCollection) {
			t.Errorf("SetCollectionDefaults of %s = %v, want ErrUnknownCollection", name, err)
		}

		if _, err := h.Store.CollectionLevels(t.Context(), tc.c); !errors.Is(err, unitsettings.ErrUnknownCollection) {
			t.Errorf("CollectionLevels of %s = %v, want ErrUnknownCollection", name, err)
		}
	}
}

func testCollectionFence(t *testing.T, h Harness) {
	t.Helper()

	fence, betaFence := h.Namespace(t, "acme"), h.Namespace(t, "beta")
	c := h.Collection(t, "acme", "payments")
	d := collectionTiming(c, unitsettings.ApplyPostMerge, false)

	for name, bad := range map[string]namespace.Fence{"stale": staleFence(fence), "another namespace": betaFence} {
		if _, err := trySetCollection(t, h, d, 0, bad); !errors.Is(err, namespace.ErrFenced) {
			t.Errorf("SetCollectionDefaults with the fence %s = %v, want ErrFenced", name, err)
		}
	}

	_, err := h.Store.SetCollectionDefaults(t.Context(), d, 0, fence, auditEntry("beta"))
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Errorf("SetCollectionDefaults with the entry of another namespace = %v, want ErrInvalidEntry", err)
	}

	read := collectionLevels(t, h, c)
	wantCollection(t, &read.Collection, collectionTiming(read.Collection.Collection, "", false), 0)
}

// wantForbidden fails the test unless err names the level that forbids the override.
func wantForbidden(t *testing.T, err error, level unitsettings.Origin) {
	t.Helper()

	var override *unitsettings.OverrideError
	if !errors.Is(err, unitsettings.ErrOverrideForbidden) || !errors.As(err, &override) || override.Level != level {
		t.Fatalf("write = %v, want ErrOverrideForbidden that names %s", err, level)
	}
}

func testCollectionForbidden(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	c := h.Collection(t, "acme", "payments")
	setTiming(t, h, fence, true, 0)

	_, err := trySetCollection(t, h, collectionTiming(c, unitsettings.ApplyPreMerge, false), 0, fence)
	wantForbidden(t, err, unitsettings.OriginNamespaceDefault)

	// The value of the namespace passes.
	setCollection(t, h, collectionTiming(c, unitsettings.ApplyPostMerge, false), 0, fence)
}

func testCollectionForbidsUnit(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	c := h.Collection(t, "acme", "payments")
	inside := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	outside := settingsFor(h.Unit(t, "acme", "pulumi", "web/dev"))

	h.Move(t, inside.Unit, c)
	setCollection(t, h, collectionTiming(c, unitsettings.ApplyPostMerge, true), 0, fence)

	inside.ApplyTiming, outside.ApplyTiming = unitsettings.ApplyPreMerge, unitsettings.ApplyPreMerge
	wantForbidden(t, tryPut(t, h, &inside, 0, fence), unitsettings.OriginCollectionDefault)

	// The forbid reaches no unit that is not in the collection.
	put(t, h, &outside, 0, fence)
}

func testLevelsNoCollection(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	unit := h.Unit(t, "acme", "pulumi", "web/prod")
	setTiming(t, h, fence, false, 0)

	levels, err := h.Store.Levels(t.Context(), unit)
	if err != nil || levels.Namespace.ApplyTiming != unitsettings.ApplyPostMerge {
		t.Fatalf("Levels = %+v, %v, want the timing of the namespace", levels, err)
	}

	if levels.Collection != noCollection() {
		t.Fatalf("collection level = %+v, want none", levels.Collection)
	}

	if _, err := h.Store.Levels(t.Context(), unit.WithUnitID("stk-absent")); !errors.Is(
		err,
		unitsettings.ErrUnknownUnit,
	) {
		t.Fatalf("Levels of a unit with another ID = %v, want ErrUnknownUnit", err)
	}
}

// wantTiming fails the test unless the unit of s still has its record at version 1 with
// pre-merge, and its effective timing is want from origin.
func wantTiming(
	t *testing.T, h Harness, unit identity.Object, want unitsettings.ApplyTiming, origin unitsettings.Origin,
) {
	t.Helper()

	rec, err := h.Store.Get(t.Context(), unit)
	if err != nil || rec.ApplyTiming != unitsettings.ApplyPreMerge || rec.Version != 1 {
		t.Fatalf("Get = %+v, %v, want the record as it was written", rec, err)
	}

	levels, err := h.Store.Levels(t.Context(), unit)
	if err != nil {
		t.Fatalf("Levels: %v", err)
	}

	c := unitsettings.Context{DefaultConnection: "", HasJobPool: false, DefaultFiles: nil}
	if got := unitsettings.Resolve(&rec, &levels, c).ApplyTiming; got.Value != want || got.Origin != origin {
		t.Fatalf("effective timing = %+v, want %s from %s", got, want, origin)
	}
}

func testCollectionMove(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	open, strict := h.Collection(t, "acme", "payments"), h.Collection(t, "acme", "search")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	s.ApplyTiming = unitsettings.ApplyPreMerge

	h.Move(t, s.Unit, open)
	setCollection(t, h, collectionTiming(strict, unitsettings.ApplyPostMerge, true), 0, fence)
	put(t, h, &s, 0, fence)

	wantTiming(t, h, s.Unit, unitsettings.ApplyPreMerge, unitsettings.OriginUnit)
	h.Move(t, s.Unit, strict)
	wantTiming(t, h, s.Unit, unitsettings.ApplyPostMerge, unitsettings.OriginCollectionDefault)
	h.Move(t, s.Unit, open)
	wantTiming(t, h, s.Unit, unitsettings.ApplyPreMerge, unitsettings.OriginUnit)
}

func testCollectionDelete(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	c := h.Collection(t, "acme", "payments")
	setCollection(t, h, collectionTiming(c, unitsettings.ApplyPostMerge, true), 0, fence)
	h.DeleteCollection(t, c)

	entries := h.Audit(t, "acme")
	keys := map[string]string{}

	for _, change := range entries[len(entries)-1].Changes {
		if change.Old != nil {
			keys[change.Key] = *change.Old
		}
	}

	if keys["applyTiming"] != "post-merge" || keys["applyTiming.allowOverride"] != "false" {
		t.Fatalf("entry of the delete = %+v, want the removed defaults", entries[len(entries)-1])
	}

	if _, err := h.Store.CollectionLevels(t.Context(), c); !errors.Is(err, unitsettings.ErrUnknownCollection) {
		t.Fatalf("CollectionLevels after the delete = %v, want ErrUnknownCollection", err)
	}

	again := collectionLevels(t, h, h.Collection(t, "acme", "payments"))
	wantCollection(t, &again.Collection, collectionTiming(again.Collection.Collection, "", false), 0)
}

func testCompletionCollection(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	d := collectionTiming(h.Collection(t, "acme", "payments"), unitsettings.ApplyPostMerge, false)
	text := func(result any) (string, bool) {
		l, ok := result.(unitsettings.Levels)

		return string(l.Collection.ApplyTiming) + "/" + strconv.FormatInt(l.Collection.Version, decimal), ok
	}
	ctx, c, ref := pending(t, h, "collection", answerOf(statusOK, text))

	if _, err := h.Store.SetCollectionDefaults(ctx, d, 0, fence, auditEntry(fence.Namespace)); err != nil {
		t.Fatalf("SetCollectionDefaults: %v", err)
	}

	if got := string(replayOf(t, h, ref).Body); !c.Stored() || got != "post-merge/1" {
		t.Errorf("stored = %t, replay = %q, want post-merge/1", c.Stored(), got)
	}
}

func testCompletionCollectionLost(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	col := h.Collection(t, "acme", "payments")
	before := len(h.Audit(t, "acme"))
	ctx, _, ref := pending(t, h, "lost-collection", answerOf(statusOK, func(any) (string, bool) { return "", true }))
	lose(t, h, ref)

	d := collectionTiming(col, unitsettings.ApplyPostMerge, false)

	_, err := h.Store.SetCollectionDefaults(ctx, d, 0, fence, auditEntry(fence.Namespace))
	if !errors.Is(err, idempotency.ErrLost) {
		t.Fatalf("SetCollectionDefaults = %v, want ErrLost", err)
	}

	read := collectionLevels(t, h, col)
	wantCollection(t, &read.Collection, collectionTiming(read.Collection.Collection, "", false), 0)

	if n := len(h.Audit(t, "acme")); n != before {
		t.Errorf("after a lost record: %d audit entries, want %d", n, before)
	}
}
