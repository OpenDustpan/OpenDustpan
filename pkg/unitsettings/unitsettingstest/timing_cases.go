package unitsettingstest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

func timingCases() []suiteCase {
	return []suiteCase{
		{name: "defaults keep the apply timing and the forbid", test: testTimingDefaults},
		{name: "set defaults with an unknown apply timing returns invalid", test: testTimingDefaultsInvalid},
		{name: "put of a timing that the namespace forbids returns forbidden", test: testTimingForbidden},
		{name: "put of the timing of the namespace passes a forbid", test: testTimingSame},
		{name: "a later forbid keeps the timing of the unit stored", test: testTimingLaterForbid},
	}
}

// timingDefaults returns the unit defaults of ns with an apply timing.
func timingDefaults(ns namespace.Name, timing unitsettings.ApplyTiming, forbid bool) unitsettings.NamespaceDefaults {
	d := poolDefaults(ns, "")
	d.ApplyTiming = timing
	d.ForbidTimingOverride = forbid

	return d
}

func setTiming(
	t *testing.T, h Harness, fence namespace.Fence, forbid bool, expected int64,
) {
	t.Helper()

	d := timingDefaults(fence.Namespace, unitsettings.ApplyPostMerge, forbid)
	if _, err := trySetDefaults(t, h, d, expected, fence); err != nil {
		t.Fatalf("SetDefaults at version %d: %v", expected, err)
	}
}

func testTimingDefaults(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")

	// The first write inserts and the second one updates. Each changes only the
	// values of the timing.
	for version, forbid := range []bool{false, true} {
		setTiming(t, h, fence, forbid, int64(version))

		d, err := h.Store.Defaults(t.Context(), fence.Namespace)
		if err != nil || d.ApplyTiming != unitsettings.ApplyPostMerge || d.ForbidTimingOverride != forbid ||
			d.Version != int64(version)+1 {
			t.Fatalf("Defaults = %+v, %v, want post-merge with forbid = %v at version %d", d, err, forbid, version+1)
		}
	}

	entries := h.Audit(t, "acme")
	if len(entries) != auditPair || len(entries[1].Changes) != 1 ||
		entries[1].Changes[0].Key != "applyTiming.allowOverride" {
		t.Fatalf("audit entries = %+v, want the second one to name the override flag alone", entries)
	}
}

func testTimingDefaultsInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")

	for _, d := range []unitsettings.NamespaceDefaults{
		timingDefaults(fence.Namespace, "later", false),
		timingDefaults(fence.Namespace, "", true),
	} {
		if _, err := trySetDefaults(t, h, d, 0, fence); !errors.Is(err, unitsettings.ErrInvalid) {
			t.Fatalf("SetDefaults of %+v = %v, want ErrInvalid", d, err)
		}
	}
}

func testTimingForbidden(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	put(t, h, &s, 0, fence)
	setTiming(t, h, fence, true, 0)

	before := len(h.Audit(t, "acme"))
	s.ApplyTiming = unitsettings.ApplyPreMerge

	err := tryPut(t, h, &s, 1, fence)

	var override *unitsettings.OverrideError
	if !errors.Is(err, unitsettings.ErrOverrideForbidden) || !errors.As(err, &override) ||
		override.Level != unitsettings.OriginNamespaceDefault {
		t.Fatalf("Put = %v, want ErrOverrideForbidden that names the namespace", err)
	}

	got, err := h.Store.Get(t.Context(), s.Unit)
	if err != nil || got.ApplyTiming != "" || got.Version != 1 || len(h.Audit(t, "acme")) != before {
		t.Fatalf("Get = %+v, %v, want the record that the refused write left", got, err)
	}
}

func testTimingSame(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	s.ApplyTiming = unitsettings.ApplyPostMerge

	setTiming(t, h, fence, true, 0)

	if got := put(t, h, &s, 0, fence); got.ApplyTiming != unitsettings.ApplyPostMerge {
		t.Fatalf("Put = %+v, want the timing post-merge", got)
	}
}

func testTimingLaterForbid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	s.ApplyTiming = unitsettings.ApplyPreMerge

	setTiming(t, h, fence, false, 0)
	put(t, h, &s, 0, fence)
	setTiming(t, h, fence, true, 1)

	// A write of another field keeps the stored timing.
	s.CodeLocation.Ref = refRelease

	got := put(t, h, &s, 1, fence)
	if got.ApplyTiming != unitsettings.ApplyPreMerge || got.CodeLocation.Ref != refRelease {
		t.Fatalf("Put = %+v, want the stored timing and the new ref", got)
	}
}
