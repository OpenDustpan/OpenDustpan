package profiletest

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// labelCases are the cases of Store.Labels, Store.SetLabels and
// Store.LabelKeys.
func labelCases() []struct {
	name string
	test func(t *testing.T, s Store)
} {
	return []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"labels are set, read, replaced and cleared", testLabelLifecycle},
		{"label keys list the values of the live profiles of one namespace", testLabelKeys},
		{"a label change on a stale set is a conflict and changes nothing", testLabelStale},
		{"labels that are not valid or above the limit are refused and change nothing", testLabelInvalid},
		{"labels of an unknown profile are not found", testLabelNotFound},
		{"a stale fence or a bad audit entry refuses a label change", testLabelFenced},
		{"a stored label that is not valid fails the read", testLabelStoredInvalid},
		{"labels keep the byte order of their keys under any collation", testLabelByteOrder},
	}
}

// labels returns the labels of pairs "key=value", in the order given.
func labels(pairs ...string) []profile.Label {
	out := make([]profile.Label, 0, len(pairs))

	for _, p := range pairs {
		k, v, _ := strings.Cut(p, "=")
		out = append(out, profile.Label{Key: k, Value: v})
	}

	return out
}

// labelChange is a change of the labels of p from before to after.
func labelChange(ns namespace.Name, p profile.Profile, before, after []profile.Label) profile.LabelChange {
	return profile.LabelChange{Namespace: ns, Profile: p.ID, Before: before, After: after}
}

// setLabels writes a label change and fails the test on an error.
func setLabels(t *testing.T, s Store, ns namespace.Namespace, c profile.LabelChange) {
	t.Helper()

	if err := s.Profiles.SetLabels(t.Context(), c, ns.Fence(), entries(ns.Name, "profile:write")); err != nil {
		t.Fatalf("SetLabels(%v): %v", c.After, err)
	}
}

// wantLabels checks the labels of p.
func wantLabels(t *testing.T, s Store, ns namespace.Name, p profile.Profile, want ...string) {
	t.Helper()

	got, err := s.Profiles.Labels(t.Context(), ns, p.ID)
	if err != nil {
		t.Fatalf("Labels: %v", err)
	}

	if fmt.Sprint(got) != fmt.Sprint(labels(want...)) {
		t.Errorf("labels = %v, want %v", got, want)
	}
}

func testLabelLifecycle(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")

	wantLabels(t, s, ns.Name, p)

	setLabels(t, s, ns, labelChange(ns.Name, p, nil, labels("env=prod", "team=payments")))
	wantLabels(t, s, ns.Name, p, "env=prod", "team=payments")

	setLabels(t, s, ns, labelChange(ns.Name, p, labels("env=prod", "team=payments"),
		labels("cost/center=", "env=staging")))
	wantLabels(t, s, ns.Name, p, "cost/center=", "env=staging")

	setLabels(t, s, ns, labelChange(ns.Name, p, labels("cost/center=", "env=staging"), nil))
	wantLabels(t, s, ns.Name, p)

	got, err := s.Profiles.Get(t.Context(), ns.Name, profile.RefByID(p.ID))
	if err != nil || got.Latest != 1 {
		t.Errorf("profile after label changes = %+v, %v, want revision 1: a label change makes no revision", got, err)
	}
}

func testLabelKeys(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	other := newNamespace(t, s, "globex")
	a := create(t, s, ns, "a")
	b := create(t, s, ns, "b")
	gone := create(t, s, ns, "gone")
	far := create(t, s, other, "far")

	setLabels(t, s, ns, labelChange(ns.Name, a, nil, labels("env=prod", "team=payments")))
	setLabels(t, s, ns, labelChange(ns.Name, b, nil, labels("env=dev", "team=payments")))
	setLabels(t, s, ns, labelChange(ns.Name, gone, nil, labels("env=old", "zone=x")))
	setLabels(t, s, other, labelChange(other.Name, far, nil, labels("env=far")))
	remove(t, s, ns, gone)

	got, err := s.Profiles.LabelKeys(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("LabelKeys: %v", err)
	}

	want := "[{env [dev prod]} {team [payments]}]"
	if fmt.Sprint(got) != want {
		t.Errorf("LabelKeys = %v, want %s", got, want)
	}

	none, err := s.Profiles.LabelKeys(t.Context(), "nowhere")
	if err != nil || len(none) != 0 {
		t.Errorf("LabelKeys of an unknown namespace = %v, %v, want an empty list", none, err)
	}
}

func testLabelStale(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")
	setLabels(t, s, ns, labelChange(ns.Name, p, nil, labels("env=prod")))

	cases := []struct {
		name   string
		before []profile.Label
	}{
		{"no labels before", nil},
		{"another value before", labels("env=dev")},
		{"another key before", labels("team=prod")},
		{"one more label before", labels("env=prod", "team=a")},
	}

	for _, tc := range cases {
		err := s.Profiles.SetLabels(t.Context(), labelChange(ns.Name, p, tc.before, labels("env=x")), ns.Fence(),
			entries(ns.Name, "profile:write"))
		wantErr(t, tc.name, err, profile.ErrConflict)
	}

	wantLabels(t, s, ns.Name, p, "env=prod")
}

func testLabelInvalid(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")

	tooMany := make([]profile.Label, 0, profile.MaxLabels+1)
	for i := range profile.MaxLabels + 1 {
		tooMany = append(tooMany, profile.Label{Key: fmt.Sprintf("k%02d", i), Value: "v"})
	}

	otherNamespace := labelChange(ns.Name, p, nil, labels("env=prod"))
	otherNamespace.Namespace = "globex"

	cases := []struct {
		name   string
		change profile.LabelChange
	}{
		{"an empty key", labelChange(ns.Name, p, nil, labels("=x"))},
		{"a key with a space", labelChange(ns.Name, p, nil, labels("a b=x"))},
		{"a key of 129 characters", labelChange(ns.Name, p, nil, labels(strings.Repeat("k", 129)+"=x"))},
		{"a value with a space", labelChange(ns.Name, p, nil, labels("env=a b"))},
		{"a value with a new line", labelChange(ns.Name, p, nil, labels("env=a\nb"))},
		{"a value outside ASCII", labelChange(ns.Name, p, nil, labels("env=ä"))},
		{"a value of 257 characters", labelChange(ns.Name, p, nil, labels("env="+strings.Repeat("v", 257)))},
		{"a key twice", labelChange(ns.Name, p, nil, labels("env=a", "env=b"))},
		{"keys out of order", labelChange(ns.Name, p, nil, labels("team=a", "env=b"))},
		{"a namespace that the fence does not name", otherNamespace},
	}

	for _, tc := range cases {
		err := s.Profiles.SetLabels(t.Context(), tc.change, ns.Fence(), entries(ns.Name, "profile:write"))
		wantErr(t, tc.name, err, profile.ErrInvalid)
	}

	err := s.Profiles.SetLabels(t.Context(), labelChange(ns.Name, p, nil, tooMany), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "more than the limit", err, profile.ErrLimit)

	wantLabels(t, s, ns.Name, p)
}

func testLabelNotFound(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	gone := create(t, s, ns, "gone")
	remove(t, s, ns, gone)

	err := s.Profiles.SetLabels(t.Context(), labelChange(ns.Name, gone, nil, labels("env=prod")), ns.Fence(),
		entries(ns.Name, "profile:write"))
	wantErr(t, "SetLabels on a deleted profile", err, profile.ErrNotFound)

	_, err = s.Profiles.Labels(t.Context(), ns.Name, gone.ID)
	wantErr(t, "Labels of a deleted profile", err, profile.ErrNotFound)

	_, err = s.Profiles.Labels(t.Context(), ns.Name, profile.NewID())
	wantErr(t, "Labels of an unknown profile", err, profile.ErrNotFound)
}

func testLabelFenced(t *testing.T, s Store) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "aws-prod")

	stale := ns.Fence()
	stale.FailoverVersion = ns.FailoverVersion - 1

	err := s.Profiles.SetLabels(t.Context(), labelChange(ns.Name, p, nil, labels("env=prod")), stale,
		entries(ns.Name, "profile:write"))
	wantErr(t, "SetLabels with a stale fence", err, namespace.ErrFenced)

	bad := entry(ns.Name, "profile:write")
	bad.Subject = ""

	err = s.Profiles.SetLabels(t.Context(), labelChange(ns.Name, p, nil, labels("env=prod")), ns.Fence(),
		[]audit.Entry{bad})
	wantErr(t, "SetLabels with an invalid entry", err, audit.ErrInvalidEntry)

	err = s.Profiles.SetLabels(t.Context(), labelChange(ns.Name, p, nil, labels("env=prod")), ns.Fence(), nil)
	wantErr(t, "SetLabels with no entry", err, profile.ErrInvalid)

	wantLabels(t, s, ns.Name, p)
}

// testLabelStoredInvalid changes a stored label to one that the service
// refuses, as a hostile restored row can. Each read of the labels fails
// closed with ErrInvalid and answers no label.
func testLabelStoredInvalid(t *testing.T, s Store) {
	t.Helper()

	if s.SetStoredLabel == nil {
		t.Skip("the store has no raw write of a label")
	}

	for i, bad := range []profile.Label{
		{Key: "bad key", Value: "x"},
		{Key: "env", Value: "x\r\ny"},
		{Key: "\u00fcml", Value: "x"},
		{Key: "env", Value: "<script>"},
	} {
		ns := newNamespace(t, s, fmt.Sprintf("acme%d", i))
		p := create(t, s, ns, "a")
		setLabels(t, s, ns, labelChange(ns.Name, p, nil, labels("env=prod")))

		s.SetStoredLabel(t, p.ID, "env", bad.Key, bad.Value)

		got, err := s.Profiles.Labels(t.Context(), ns.Name, p.ID)
		if !errors.Is(err, profile.ErrInvalid) || got != nil {
			t.Errorf("Labels with the stored label %q=%q = %v, %v, want no label and %v",
				bad.Key, bad.Value, got, err, profile.ErrInvalid)
		}

		keys, err := s.Profiles.LabelKeys(t.Context(), ns.Name)
		if !errors.Is(err, profile.ErrInvalid) || keys != nil {
			t.Errorf("LabelKeys with the stored label %q=%q = %v, %v, want no key and %v",
				bad.Key, bad.Value, keys, err, profile.ErrInvalid)
		}
	}
}

// testLabelByteOrder gives the label columns a collation that sorts "app"
// before "Env", and shows that the store still reads the labels in the byte
// order that a label change needs: a second change on the set it read is
// accepted.
func testLabelByteOrder(t *testing.T, s Store) {
	t.Helper()

	if s.LabelCollation == nil {
		t.Skip("the store keeps one order of the labels")
	}

	s.LabelCollation(t)

	ns := newNamespace(t, s, "acme")
	p := create(t, s, ns, "a")
	setLabels(t, s, ns, labelChange(ns.Name, p, nil, labels("Env=prod", "app=web")))
	wantLabels(t, s, ns.Name, p, "Env=prod", "app=web")

	setLabels(t, s, ns, labelChange(ns.Name, p, labels("Env=prod", "app=web"), labels("Env=prod", "app=api")))
	wantLabels(t, s, ns.Name, p, "Env=prod", "app=api")

	keys, err := s.Profiles.LabelKeys(t.Context(), ns.Name)
	if err != nil || fmt.Sprint(keys) != "[{Env [prod]} {app [api]}]" {
		t.Errorf("LabelKeys = %v, %v, want Env before app", keys, err)
	}
}
