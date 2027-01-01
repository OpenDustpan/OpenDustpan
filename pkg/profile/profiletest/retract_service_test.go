package profiletest_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/profile"
)

// retractAs retracts revision number of app as subject with reason.
func (fx tagFixture) retractAs(
	t *testing.T, subject, reason string, number, replacement int,
) (profile.Revision, error) {
	t.Helper()

	a := openActor(subject)
	a.By.Reason = reason

	_, r, err := fx.svc.Retract(t.Context(), a, fx.target(), number, replacement)

	return r, err
}

// rollbackAs rolls app back to revision to as subject.
func (fx tagFixture) rollbackAs(t *testing.T, subject string, base, to int) (profile.Revision, error) {
	t.Helper()

	a := openActor(subject)
	a.By.Reason = "back"

	_, r, err := fx.svc.Rollback(t.Context(), a, fx.target(), base, to)

	return r, err
}

// TestRetractRefusals is the hostile table of a retract on the service layer:
// each refusal comes before the store, retracts nothing, and moves no tag. A
// refusal of profile:open writes an audit entry with the outcome denied.
func TestRetractRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		subject     string
		reason      string
		number      int
		replacement int
		want        error
		denied      bool
	}{
		{"no reason", "admin", "", 1, 3, profile.ErrInvalid, false},
		{"a reason of spaces", "admin", "   ", 1, 3, profile.ErrInvalid, false},
		{"a reason that is too long", "admin", strings.Repeat("r", 501), 1, 3, profile.ErrInvalid, false},
		{"the newest revision", "admin", "why", 3, 1, profile.ErrInvalid, false},
		{"revision 0", "admin", "why", 0, 1, profile.ErrInvalid, false},
		{"a negative revision", "admin", "why", -1, 1, profile.ErrInvalid, false},
		{"a replacement that does not exist", "admin", "why", 1, 9, profile.ErrNotFound, false},
		{"no earlier revision for the default replacement", "admin", "why", 1, 0, profile.ErrInvalid, false},
		{"a caller with profile:write only", "writer", "why", 1, 3, identity.ErrDenied, false},
		{"a caller with profile:read only", "reader", "why", 1, 3, identity.ErrDenied, false},
		{"a tag move that is a routing change with no profile:open", "manager", "why", 1, 2, identity.ErrDenied, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRetractRefusal(t, retractRefusal{
				subject: tc.subject, reason: tc.reason, number: tc.number, replacement: tc.replacement,
				want: tc.want, denied: tc.denied,
			})
		})
	}
}

// retractRefusal is one row of TestRetractRefusals.
type retractRefusal struct {
	subject     string
	reason      string
	number      int
	replacement int
	want        error
	denied      bool
}

// runRetractRefusal tags revision 1 as stable, runs the refused retract of
// tc, and checks the error, that the store saw no call, the tag, and for a
// denial the audit entry.
func runRetractRefusal(t *testing.T, tc retractRefusal) {
	t.Helper()

	fx := newTagFixture(t)
	if _, err := fx.setTagAs(t, "admin", "stable", 1); err != nil {
		t.Fatalf("tag stable: %v", err)
	}

	before := len(fx.m.entries[fx.ns])

	_, err := fx.retractAs(t, tc.subject, tc.reason, tc.number, tc.replacement)
	if !errors.Is(err, tc.want) {
		t.Fatalf("Retract error = %v, want %v", err, tc.want)
	}

	// The service refuses each row before the store: the store guard is a
	// second layer that this test does not rely on.
	if got := fx.retracts.Load(); got != 0 {
		t.Errorf("Store.Retract calls = %d, want 0", got)
	}

	if got := fx.tagRevision(t, "stable"); got != 1 {
		t.Errorf("tag stable after the refusal = %d, want 1", got)
	}

	if tc.denied {
		wantOneDenied(t, fx, before)
	}
}

// wantOneDenied checks that the namespace of fx holds one entry more than
// before, and that it is denied for profile:open.
func wantOneDenied(t *testing.T, fx tagFixture, before int) {
	t.Helper()

	e := lastEntry(t, fx.openFixture)
	if len(fx.m.entries[fx.ns]) != before+1 || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(identity.ActionProfileOpen) {
		t.Errorf("audit entry = %s %s, want one entry denied for profile:open", e.Action, e.Outcome)
	}
}

// TestRetractMovesTags retracts revision 2 with the default replacement: the
// tag moves to revision 1, the audit entry and the notification name the
// move, and nobody imports, tags, reveals or rolls back to revision 2.
func TestRetractMovesTags(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)
	if _, err := fx.setTagAs(t, "admin", "stable", 2); err != nil {
		t.Fatalf("tag stable: %v", err)
	}

	r, err := fx.retractAs(t, "admin", "a secret in a plain value", 2, 0)
	if err != nil || r.Retracted == nil || r.Retracted.Replacement != 1 {
		t.Fatalf("Retract = %+v, %v, want revision 2 retracted for revision 1", r.Retracted, err)
	}

	if got := fx.tagRevision(t, "stable"); got != 1 {
		t.Errorf("tag stable = %d, want 1", got)
	}

	checkRetractRecord(t, fx)
	checkRetractedRefused(t, fx)
}

// checkRetractRecord checks the audit entry and the notification of the
// retract of revision 2 of app.
func checkRetractRecord(t *testing.T, fx tagFixture) {
	t.Helper()

	e := lastEntry(t, fx.openFixture)
	if e.Action != string(identity.ActionProfileManage) || e.Reason != "a secret in a plain value" ||
		!hasChange(e, "retracted", "", "2") || !hasChange(e, "tag stable", "2", "1") {
		t.Errorf("audit entry = %+v, want the retract and the tag move", e)
	}

	notes := fx.notes.all()
	last := notes[len(notes)-1]

	if last.Type != notify.ProfileRevisionRetracted || last.Attributes["tags"] != "stable" || last.Validate() != nil {
		t.Errorf("notification = %+v, want a valid %s that names the tag", last, notify.ProfileRevisionRetracted)
	}
}

// checkRetractedRefused checks that nobody imports, tags, reveals, rolls back
// to or retracts again revision 2 of app.
func checkRetractedRefused(t *testing.T, fx tagFixture) {
	t.Helper()

	createOpenProfile(t, fx.openFixture, "host", importDoc())

	if _, err := saveAs(t, fx.openFixture, "admin", "host", importDoc("app@2")); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("import of a retracted revision = %v, want ErrInvalid", err)
	}

	calls := fx.setTags.Load()

	if _, err := fx.setTagAs(t, "admin", "canary", 2); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("tag on a retracted revision = %v, want ErrInvalid", err)
	}

	// The service refuses before the store: the store guard is a second
	// layer that this test does not rely on.
	if got := fx.setTags.Load(); got != calls {
		t.Errorf("Store.SetTag calls = %d, want %d", got, calls)
	}

	if _, err := fx.rollbackAs(t, "admin", 3, 2); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("rollback to a retracted revision = %v, want ErrInvalid", err)
	}

	if _, err := fx.retractAs(t, "admin", "again", 2, 1); !errors.Is(err, profile.ErrConflict) {
		t.Errorf("second retract = %v, want ErrConflict", err)
	}

	_, err := fx.svc.Read(t.Context(), openActor("admin"), fx.target(), profile.ReadOptions{
		Fresh: func() error { return nil }, Revision: 2, Tag: "", Reveal: true,
	})
	if !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("reveal of a retracted revision = %v, want ErrInvalid", err)
	}

	if e := lastEntry(t, fx.openFixture); e.Kind != audit.KindReveal || e.Outcome != audit.OutcomeFailure {
		t.Errorf("audit entry of the refused reveal = %s %s, want reveal failure", e.Kind, e.Outcome)
	}

	view, err := fx.svc.Read(t.Context(), openActor("reader"), fx.target(), profile.ReadOptions{
		Fresh: nil, Revision: 2, Tag: "", Reveal: false,
	})
	if err != nil || view.Revision.Retracted == nil {
		t.Errorf("read of a retracted revision = %+v, %v, want the text with the retraction", view.Revision, err)
	}
}

// TestRetractNeedsNoOpenWithNoTag shows that a retract that moves no tag
// needs no profile:open, also when the two documents differ in their routing.
func TestRetractNeedsNoOpenWithNoTag(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)

	if _, err := fx.retractAs(t, "manager", "why", 1, 2); err != nil {
		t.Fatalf("Retract with no tag: %v", err)
	}
}

// TestRetractRefusesRetracted proves the two service checks of a retracted
// revision before the store: a second retract of a revision answers
// ErrConflict, and a replacement that is retracted answers ErrInvalid also
// when no tag moves.
func TestRetractRefusesRetracted(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)

	if _, err := fx.retractAs(t, "admin", "why", 2, 1); err != nil {
		t.Fatalf("Retract revision 2: %v", err)
	}

	if _, err := fx.retractAs(t, "admin", "why", 2, 1); !errors.Is(err, profile.ErrConflict) {
		t.Errorf("second Retract of revision 2 = %v, want ErrConflict", err)
	}

	if _, err := fx.retractAs(t, "admin", "why", 1, 2); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("Retract with the retracted replacement 2 = %v, want ErrInvalid", err)
	}

	// The service refuses both before the store: the store guards are a
	// second layer that this test does not rely on.
	if got := fx.retracts.Load(); got != 1 {
		t.Errorf("Store.Retract calls = %d, want 1", got)
	}
}

// TestRollback is the table of a rollback on the service layer.
func TestRollback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject string
		base    int
		to      int
		want    error
		denied  bool
	}{
		{"a rollback with no routing change", "writer", 3, 1, nil, false},
		{"a routing change with no profile:open", "writer", 3, 2, identity.ErrDenied, true},
		{"a routing change with profile:open", "admin", 3, 2, nil, false},
		{"the newest revision", "admin", 3, 3, profile.ErrInvalid, false},
		{"revision 0", "admin", 3, 0, profile.ErrInvalid, false},
		{"a revision that does not exist", "admin", 3, 9, profile.ErrInvalid, false},
		{"a stale base", "admin", 2, 1, profile.ErrConflict, false},
		{"a caller with profile:read only", "reader", 3, 1, identity.ErrDenied, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRollback(t, rollbackRow{subject: tc.subject, base: tc.base, to: tc.to, want: tc.want, denied: tc.denied})
		})
	}
}

// rollbackRow is one row of TestRollback.
type rollbackRow struct {
	subject string
	base    int
	to      int
	want    error
	denied  bool
}

// runRollback runs one row of TestRollback: a rollback of app, with its
// error, and a denied entry when the row says so.
func runRollback(t *testing.T, tc rollbackRow) {
	t.Helper()

	fx := newTagFixture(t)
	before := len(fx.m.entries[fx.ns])

	r, err := fx.rollbackAs(t, tc.subject, tc.base, tc.to)
	if !errors.Is(err, tc.want) {
		t.Fatalf("Rollback error = %v, want %v", err, tc.want)
	}

	if tc.want == nil {
		checkRolledBack(t, fx, r, tc.to)

		return
	}

	if got := mustLatest(t, fx); got != 3 {
		t.Errorf("newest revision after the refusal = %d, want 3", got)
	}

	if tc.denied {
		e := lastEntry(t, fx.openFixture)
		if len(fx.m.entries[fx.ns]) != before+1 || e.Outcome != audit.OutcomeDenied {
			t.Errorf("audit entry = %s %s, want one denied entry", e.Action, e.Outcome)
		}
	}
}

// checkRolledBack checks that r is revision 4 with the document of revision
// to, and that its audit entry names the rollback.
func checkRolledBack(t *testing.T, fx tagFixture, r profile.Revision, to int) {
	t.Helper()

	old, err := fx.m.Revision(t.Context(), fx.ns, mustID(t, fx.openFixture, "app"), profile.At{Number: to, Tag: ""})
	if err != nil || r.Number != 4 || r.SHA256 != old.SHA256 || r.Reason != "back" {
		t.Errorf("rollback = revision %d %s %q, want 4 with the document of revision %d (%s): %v", r.Number,
			r.SHA256, r.Reason, to, old.SHA256, err)
	}

	if e := lastEntry(t, fx.openFixture); !hasChange(e, "rollback to", "", strconv.Itoa(to)) {
		t.Errorf("audit changes = %+v, want the rollback to %d", e.Changes, to)
	}
}

func mustLatest(t *testing.T, fx tagFixture) int {
	t.Helper()

	p, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName("app"))
	if err != nil {
		t.Fatalf("get app: %v", err)
	}

	return p.Latest
}

// TestRollbackRoutingChangeIsAudited rolls back to a revision whose exports
// differ, with no new read: the routing check refuses a caller with no
// profile:open, and writes an audit entry with the outcome denied.
func TestRollbackRoutingChangeIsAudited(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)
	createOpenProfile(t, fx.openFixture, "exp",
		"schemaVersion: 1\nvalues:\n  region: eu\nexports:\n  variables: { AWS_REGION: \"${ values.region }\" }\n")

	if _, err := saveAs(t, fx.openFixture, "admin", "exp", "schemaVersion: 1\nvalues:\n  region: eu\n"); err != nil {
		t.Fatalf("save exp: %v", err)
	}

	before := len(fx.m.entries[fx.ns])
	a := openActor("writer")

	_, _, err := fx.svc.Rollback(t.Context(), a, profile.Target{Namespace: fx.ns, Ref: profile.RefByName("exp")}, 2, 1)
	if _, ok := errors.AsType[*profile.RoutingError](err); !ok {
		t.Fatalf("Rollback = %v, want a routing error", err)
	}

	wantOneDenied(t, fx, before)
}

// TestRetractChecksTheProfileObject shows that a retract checks
// profile:manage on the object of the profile: a grant on app allows it, and
// a grant on another profile does not.
func TestRetractChecksTheProfileObject(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		manageOn string
		want     error
	}{
		{name: "manage on the profile", manageOn: "app", want: nil},
		{name: "manage on another profile", manageOn: "c", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newTagFixture(t)

			obj, err := profile.ObjectOf(fx.ns, mustID(t, fx.openFixture, tc.manageOn))
			if err != nil {
				t.Fatalf("ObjectOf: %v", err)
			}

			fx.grants["keeper "+obj.String()] = []identity.Action{read, manage}

			if _, err = fx.retractAs(t, "keeper", "a secret in a plain value", 1, 3); !errors.Is(err, tc.want) {
				t.Fatalf("retract of revision 1 of app: got %v, want %v", err, tc.want)
			}
		})
	}
}

// retractNewestInMemory marks the newest revision of the profile id retracted
// with no replacement, as a restore can.
func retractNewestInMemory(t *testing.T, fx openFixture, id profile.ID) {
	t.Helper()

	fx.m.mu.Lock()
	defer fx.m.mu.Unlock()

	stored, ok := fx.m.profiles[id]
	if !ok {
		t.Fatalf("profile %s is not in the memory store", id)
	}

	stored.revisions[len(stored.revisions)-1].Retracted = &profile.Retraction{
		Replacement: 0, Reason: "restored", By: "admin", At: openNow(),
	}
}

// TestOpenRefusesARetractedNewestRevision marks the newest revision of base
// retracted in the memory store, as a restored backup can, and shows that an
// open of base and an open of a profile that imports base fail closed with
// ErrInvalid and an access entry with the outcome failure.
func TestOpenRefusesARetractedNewestRevision(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"base", "root"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  region: eu-west-1\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [base]\n")

			base := mustID(t, fx, "base")

			retractNewestInMemory(t, fx, base)

			failures := entriesWithOutcome(fx, audit.OutcomeFailure)

			_, err := openAs(t, fx, "admin", openSpec{
				ref: profile.RefByName(profile.Name(name)), paths: nil, consumer: profile.OpenConsumerAPI, duration: 0,
			})
			if !errors.Is(err, profile.ErrInvalid) {
				t.Fatalf("open of %s: got %v, want %v", name, err, profile.ErrInvalid)
			}

			if !strings.Contains(err.Error(), "save a new revision") || strings.Contains(err.Error(), "roll back") ||
				strings.Contains(err.Error(), "each other revision") {
				t.Errorf("open of %s: got %q, want a text that says to save a new revision", name, err)
			}

			if got := entriesWithOutcome(fx, audit.OutcomeFailure); got != failures+1 {
				t.Errorf("failure entries = %d, want %d", got, failures+1)
			}
		})
	}
}
