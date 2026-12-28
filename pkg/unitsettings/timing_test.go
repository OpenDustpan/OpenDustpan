package unitsettings_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

const (
	post = unitsettings.ApplyPostMerge
	pre  = unitsettings.ApplyPreMerge
)

func timingDefaults(timing unitsettings.ApplyTiming, forbid bool) unitsettings.NamespaceDefaults {
	return unitsettings.NamespaceDefaults{
		Namespace: "acme", Pool: "", ApplyTiming: timing, ForbidTimingOverride: forbid, Version: 1,
		UpdatedAt: time.Time{},
	}
}

// levels returns the levels above a unit in a collection with a timing.
func levels(d unitsettings.NamespaceDefaults, timing unitsettings.ApplyTiming, forbid bool) *unitsettings.Levels {
	return &unitsettings.Levels{Namespace: d, Collection: unitsettings.CollectionDefaults{
		Collection:  identity.CollectionObject("acme", "payments").WithCollectionID("col-1"),
		ApplyTiming: timing, ForbidTimingOverride: forbid, Version: 1, UpdatedAt: time.Time{},
	}}
}

// TestResolveApplyTimingOverThreeLevels checks the order of the levels: the widest level
// that forbids overrides, then the unit, the collection, the namespace and the built-in.
func TestResolveApplyTimingOverThreeLevels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		ns               unitsettings.ApplyTiming
		nsForbids        bool
		collection       unitsettings.ApplyTiming
		collectionForbid bool
		unit             unitsettings.ApplyTiming
		want             unitsettings.ApplyTiming
		origin           unitsettings.Origin
	}{
		{"the collection alone", "", false, pre, false, "", pre, unitsettings.OriginCollectionDefault},
		{"the collection over the namespace", post, false, pre, false, "", pre, unitsettings.OriginCollectionDefault},
		{"the unit over both", post, false, post, false, pre, pre, unitsettings.OriginUnit},
		{"the collection sets none", pre, false, "", false, "", pre, unitsettings.OriginNamespaceDefault},
		{"the collection forbids", pre, false, post, true, pre, post, unitsettings.OriginCollectionDefault},
		{"both forbid", post, true, pre, true, pre, post, unitsettings.OriginNamespaceDefault},
		{"only the namespace forbids", post, true, pre, false, pre, post, unitsettings.OriginNamespaceDefault},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				s unitsettings.Settings
				c unitsettings.Context
			)

			s.ApplyTiming = tc.unit

			l := levels(timingDefaults(tc.ns, tc.nsForbids), tc.collection, tc.collectionForbid)
			if got := unitsettings.Resolve(&s, l, c).ApplyTiming; got.Value != tc.want || got.Origin != tc.origin {
				t.Fatalf("effective apply timing = %+v, want %s from %s", got, tc.want, tc.origin)
			}
		})
	}
}

// TestCheckCollectionOverride checks which timing of a collection a namespace refuses.
func TestCheckCollectionOverride(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		old, next unitsettings.ApplyTiming
		forbid    bool
		refused   bool
	}{
		{"another value", "", pre, true, true},
		{"another value that the namespace allows", "", pre, false, false},
		{"the value of the namespace", "", post, true, false},
		{"no value", pre, "", true, false},
		{"a value that the collection holds already", pre, pre, true, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ns := timingDefaults(post, tc.forbid)
			old, next := levels(ns, tc.old, false).Collection, levels(ns, tc.next, false).Collection

			err := unitsettings.CheckCollectionOverride(&old, &next, ns)
			if errors.Is(err, unitsettings.ErrOverrideForbidden) != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("CheckCollectionOverride = %v, want refused = %v", err, tc.refused)
			}
		})
	}
}

func TestResolveApplyTiming(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		unit   unitsettings.ApplyTiming
		ns     unitsettings.ApplyTiming
		forbid bool
		want   unitsettings.ApplyTiming
		origin unitsettings.Origin
	}{
		{"no level sets it", "", "", false, post, unitsettings.OriginBuiltIn},
		{"the unit inherits", "", pre, false, pre, unitsettings.OriginNamespaceDefault},
		{"the unit wins", pre, post, false, pre, unitsettings.OriginUnit},
		{"the unit sets it alone", pre, "", false, pre, unitsettings.OriginUnit},
		{"a later forbid wins", pre, post, true, post, unitsettings.OriginNamespaceDefault},
		{"the forbid gives the unit its value", "", pre, true, pre, unitsettings.OriginNamespaceDefault},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var s unitsettings.Settings

			s.ApplyTiming = tc.unit

			got := unitsettings.Resolve(&s, levels(timingDefaults(tc.ns, tc.forbid), "", false),
				unitsettings.Context{DefaultConnection: "", HasJobPool: false, DefaultFiles: nil}).ApplyTiming
			if got.Value != tc.want || got.Origin != tc.origin {
				t.Fatalf("effective apply timing = %+v, want %s from %s", got, tc.want, tc.origin)
			}
		})
	}
}

func TestCheckOverride(t *testing.T) {
	t.Parallel()

	with := func(timing unitsettings.ApplyTiming) *unitsettings.Settings {
		var s unitsettings.Settings

		s.ApplyTiming = timing

		return &s
	}

	cases := []struct {
		name     string
		old      *unitsettings.Settings
		next     unitsettings.ApplyTiming
		defaults unitsettings.NamespaceDefaults
		refused  bool
	}{
		{"an override that the namespace allows", nil, pre, timingDefaults(post, false), false},
		{"another value on a new record", nil, pre, timingDefaults(post, true), true},
		{"another value over an empty one", with(""), pre, timingDefaults(post, true), true},
		{"another value over the value of the namespace", with(post), pre, timingDefaults(post, true), true},
		{"the value of the namespace", with(""), post, timingDefaults(post, true), false},
		{"no value", with(pre), "", timingDefaults(post, true), false},
		{"a value that the record holds already", with(pre), pre, timingDefaults(post, true), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := unitsettings.CheckOverride(tc.old, with(tc.next), levels(tc.defaults, "", false))
			if errors.Is(err, unitsettings.ErrOverrideForbidden) != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("CheckOverride = %v, want refused = %v", err, tc.refused)
			}

			if tc.refused && !strings.Contains(err.Error(), string(unitsettings.OriginNamespaceDefault)) {
				t.Fatalf("CheckOverride = %q, want the name of the level", err)
			}
		})
	}
}

func TestApplyTimingAllowlist(t *testing.T) {
	t.Parallel()

	for _, timing := range []unitsettings.ApplyTiming{"later", "Post-merge", "post-merge ", "post-merge\n"} {
		var s unitsettings.Settings

		s.Unit = testUnit(t)
		s.ApplyTiming = timing

		if err := s.Validate(); !errors.Is(err, unitsettings.ErrInvalid) {
			t.Errorf("Validate of settings with %q = %v, want ErrInvalid", timing, err)
		}

		if _, err := unitsettings.Marshal(&s); !errors.Is(err, unitsettings.ErrInvalid) {
			t.Errorf("Marshal of settings with %q = %v, want ErrInvalid", timing, err)
		}

		if err := timingDefaults(timing, false).Validate(); !errors.Is(err, unitsettings.ErrInvalid) {
			t.Errorf("Validate of defaults with %q = %v, want ErrInvalid", timing, err)
		}
	}

	if _, err := unitsettings.Parse([]byte(`{"applyTiming":"later"}`)); !errors.Is(err, unitsettings.ErrInvalid) {
		t.Errorf("Parse of a stored timing that is not known = %v, want ErrInvalid", err)
	}

	if err := timingDefaults("", true).Validate(); !errors.Is(err, unitsettings.ErrInvalid) {
		t.Errorf("Validate of a forbid with no timing = %v, want ErrInvalid", err)
	}
}

func TestDefaultsEntryNamesTheTiming(t *testing.T) {
	t.Parallel()

	var base audit.Entry

	got := unitsettings.DefaultsEntry(base, timingDefaults("", false), timingDefaults(post, true)).Changes

	want := map[string][2]string{
		"applyTiming":               {"", "post-merge"},
		"applyTiming.allowOverride": {"true", "false"},
	}
	text := func(s *string) string {
		if s == nil {
			return ""
		}

		return *s
	}
	if len(got) != len(want) {
		t.Fatalf("changes = %+v, want %v", got, want)
	}

	for _, c := range got {
		if v, ok := want[c.Key]; !ok || text(c.Old) != v[0] || c.New != v[1] {
			t.Errorf("change = %+v, want %v", c, want)
		}
	}
}

// TestChangeEntryNamesTheTiming checks the audit entry of a new timing of a unit.
func TestChangeEntryNamesTheTiming(t *testing.T) {
	t.Parallel()

	old, next := validSettings(t), validSettings(t)
	old.ApplyTiming, next.ApplyTiming = unitsettings.ApplyPostMerge, unitsettings.ApplyPreMerge

	var base audit.Entry

	got := unitsettings.ChangeEntry(base, &old, &next).Changes
	if len(got) != 1 || got[0].Key != "applyTiming" || got[0].Old == nil || *got[0].Old != "post-merge" ||
		got[0].New != "pre-merge" {
		t.Fatalf("changes = %+v, want the apply timing with its old and new value", got)
	}
}
