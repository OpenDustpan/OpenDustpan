package profiletest_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/profile"
)

// patchAs applies a label patch to app as subject, with reason in the audit
// entry.
func (fx tagFixture) patchAs(
	t *testing.T, subject, reason string, patch map[string]*string,
) ([]profile.Label, error) {
	t.Helper()

	a := openActor(subject)
	a.By.Reason = reason

	_, got, err := fx.svc.UpdateLabels(t.Context(), a, fx.target(), patch)

	return got, err
}

// deletePatch returns a label patch that deletes n keys.
func deletePatch(n int) map[string]*string {
	out := make(map[string]*string, n)
	for i := range n {
		out[fmt.Sprintf("gone%03d", i)] = nil
	}

	return out
}

// TestUpdateLabelsRefusals is the hostile table of a label change on the
// service layer: each refusal comes before the store and leaves the labels as
// they were.
func TestUpdateLabelsRefusals(t *testing.T) {
	t.Parallel()

	many := map[string]*string{}
	for i := range profile.MaxLabels {
		many[fmt.Sprintf("k%02d", i)] = new("v")
	}

	// Deletes of keys that do not exist leave the labels in the limit, so
	// only the bound of the patch size refuses this patch.
	deletes := deletePatch(2*profile.MaxLabels + 1)

	tests := []struct {
		name    string
		subject string
		reason  string
		patch   map[string]*string
		want    error
	}{
		{"an empty key", "admin", "", map[string]*string{"": new("x")}, profile.ErrInvalid},
		{"a key with a space", "admin", "", map[string]*string{"a b": new("x")}, profile.ErrInvalid},
		{"a delete of a key with a space", "admin", "", map[string]*string{"a b": nil}, profile.ErrInvalid},
		{
			"a key of 129 characters", "admin", "",
			map[string]*string{strings.Repeat("k", 129): new("x")},
			profile.ErrInvalid,
		},
		{"a value with a new line", "admin", "", map[string]*string{"env": new("a\nb")}, profile.ErrInvalid},
		{"a value outside ASCII", "admin", "", map[string]*string{"env": new("ä")}, profile.ErrInvalid},
		{
			"a reason that is too long", "admin", strings.Repeat("r", 501),
			map[string]*string{"env": new("x")},
			profile.ErrInvalid,
		},
		{"one label above the limit", "admin", "", many, profile.ErrLimit},
		{"a patch with more keys than two full profiles", "admin", "", deletes, profile.ErrInvalid},
		{"a caller with no profile:write", "reader", "", map[string]*string{"env": new("x")}, identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newTagFixture(t)
			if _, err := fx.patchAs(t, "admin", "", map[string]*string{"team": new("payments")}); err != nil {
				t.Fatalf("label team: %v", err)
			}

			calls := fx.setLabels.Load()

			_, err := fx.patchAs(t, tc.subject, tc.reason, tc.patch)
			if !errors.Is(err, tc.want) {
				t.Fatalf("UpdateLabels error = %v, want %v", err, tc.want)
			}

			// The service refuses each row before the store: the store guard
			// is a second layer that this test does not rely on.
			if got := fx.setLabels.Load(); got != calls {
				t.Errorf("Store.SetLabels calls = %d, want %d", got, calls)
			}

			_, got, err := fx.svc.Labels(t.Context(), openActor("reader"), fx.target())
			if err != nil || fmt.Sprint(got) != "[{team payments}]" {
				t.Errorf("labels after the refusal = %v, %v, want team=payments", got, err)
			}
		})
	}
}

// TestUpdateLabelsLifecycle sets, changes and removes labels with
// profile:write only, and checks the audit entries, the notifications and the
// label keys of the namespace.
func TestUpdateLabelsLifecycle(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)

	got, err := fx.patchAs(t, "writer", "set", map[string]*string{"team": new("payments"), "env": new("prod")})
	if err != nil || fmt.Sprint(got) != "[{env prod} {team payments}]" {
		t.Fatalf("first patch = %v, %v", got, err)
	}

	e := lastEntry(t, fx.openFixture)
	if e.Reason != "set" || !hasChange(e, "label env", "", "prod") || !hasChange(e, "label team", "", "payments") {
		t.Errorf("audit entry = %+v, want the two new labels and the reason", e)
	}

	got, err = fx.patchAs(t, "writer", "", map[string]*string{"env": new("staging"), "team": nil})
	if err != nil || fmt.Sprint(got) != "[{env staging}]" {
		t.Fatalf("second patch = %v, %v", got, err)
	}

	e = lastEntry(t, fx.openFixture)
	if !hasChange(e, "label env", "prod", "staging") || !hasChange(e, "label team", "payments", "") {
		t.Errorf("audit changes = %+v, want env prod -> staging and team removed", e.Changes)
	}

	before := len(fx.m.entries[fx.ns])

	if _, err = fx.patchAs(t, "writer", "", map[string]*string{"env": new("staging"), "gone": nil}); err != nil {
		t.Fatalf("patch that changes nothing: %v", err)
	}

	if len(fx.m.entries[fx.ns]) != before {
		t.Error("a patch that changes nothing wrote an audit entry")
	}

	checkLabelNotes(t, fx)
	checkLabelKeys(t, fx)
}

// checkLabelNotes checks the two notifications of TestUpdateLabelsLifecycle.
func checkLabelNotes(t *testing.T, fx tagFixture) {
	t.Helper()

	notes := fx.notes.all()
	if len(notes) != 2 || notes[1].Type != notify.ProfileLabelChanged || notes[1].Attributes["keys"] != "env,team" ||
		notes[1].Validate() != nil {
		t.Errorf("notifications = %+v, want two valid %s, the second for env and team", notes,
			notify.ProfileLabelChanged)
	}
}

// checkLabelKeys checks the label keys of the namespace and that they need
// profile:read.
func checkLabelKeys(t *testing.T, fx tagFixture) {
	t.Helper()

	keys, err := fx.svc.LabelKeys(t.Context(), openActor("reader"), fx.ns)
	if err != nil || fmt.Sprint(keys) != "[{env [staging]}]" {
		t.Errorf("LabelKeys = %v, %v, want env with staging", keys, err)
	}

	if _, err = fx.svc.LabelKeys(t.Context(), openActor("nobody"), fx.ns); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("LabelKeys with no profile:read = %v, want ErrDenied", err)
	}
}

// hasChange reports whether e holds the change key from old to newValue. An
// empty old means no old value.
func hasChange(e audit.Entry, key, old, newValue string) bool {
	for _, c := range e.Changes {
		if c.Key != key || c.New != newValue {
			continue
		}

		if (c.Old == nil && old == "") || (c.Old != nil && *c.Old == old) {
			return true
		}
	}

	return false
}
