package profiletest_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/profile"
)

// tagNotes is an outbox that keeps each notification. It serves Append
// only: the service calls no other method.
type tagNotes struct {
	notify.Outbox

	mu    sync.Mutex
	notes []notify.Notification
}

func (n *tagNotes) Append(_ context.Context, _ namespace.Fence, ns []notify.Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.notes = append(n.notes, ns...)

	return nil
}

func (n *tagNotes) all() []notify.Notification {
	n.mu.Lock()
	defer n.mu.Unlock()

	return append([]notify.Notification(nil), n.notes...)
}

// countedTags is a profile store that counts the calls of SetTag and of
// SetLabels, so a test shows that the service refused a write before the
// store.
type countedTags struct {
	profile.Store

	calls    *atomic.Int64
	labels   *atomic.Int64
	retracts *atomic.Int64
}

func (c countedTags) Retract(ctx context.Context, r profile.Retract, f namespace.Fence, es []audit.Entry) error {
	c.retracts.Add(1)

	return c.Store.Retract(ctx, r, f, es)
}

func (c countedTags) SetLabels(
	ctx context.Context, ch profile.LabelChange, f namespace.Fence, es []audit.Entry,
) error {
	c.labels.Add(1)

	return c.Store.SetLabels(ctx, ch, f, es)
}

func (c countedTags) SetTag(
	ctx context.Context, m profile.TagMove, f namespace.Fence, es []audit.Entry,
) error {
	c.calls.Add(1)

	return c.Store.SetTag(ctx, m, f, es)
}

// tagFixture is an open fixture whose service sends notifications to notes.
// The profile app has three revisions: 1 and 3 hold plain values, and 2
// imports the profile c, so a move between 1 or 3 and 2 is a routing change.
type tagFixture struct {
	openFixture

	notes *tagNotes
	// setTags counts the calls of Store.SetTag, and setLabels the calls of
	// Store.SetLabels.
	setTags   *atomic.Int64
	setLabels *atomic.Int64
	retracts  *atomic.Int64
}

func newTagFixture(t *testing.T) tagFixture {
	t.Helper()

	fx := newOpenFixture(t)
	notes := &tagNotes{Outbox: nil, mu: sync.Mutex{}, notes: nil}

	// A notification names the stable ID of its namespace.
	acme := fx.m.namespaces[fx.ns]
	acme.ID = namespace.NewID()
	fx.m.namespaces[fx.ns] = acme

	setTags, setLabels, retracts := &atomic.Int64{}, &atomic.Int64{}, &atomic.Int64{}

	svc, err := profile.NewService(profile.Config{
		Store: countedTags{
			Store:    fx.m,
			calls:    setTags,
			labels:   setLabels,
			retracts: retracts,
		},
		Namespaces: memNamespaces{m: fx.m},
		Sealer:     scopedSealer{},
		Audit:      memAudit{m: fx.m},
		Authorizer: grantsFunc(fx.grants),
		Sessions:   memSessions{m: fx.m},
		Evaluator:  stubEvaluator{},
		Notifier:   notes,
		Now:        openNow,
		Retention:  0,
		Logger:     nil,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	fx.svc = svc
	fx.grants["writer"] = []identity.Action{read, write}
	fx.grants["manager"] = []identity.Action{read, write, manage}

	createOpenProfile(t, fx, "c", importDoc())
	createOpenProfile(t, fx, "app", importDoc())

	for _, doc := range []string{importDoc("c"), "schemaVersion: 1\nvalues:\n  x: 3\n"} {
		if _, err = saveAs(t, fx, "admin", "app", doc); err != nil {
			t.Fatalf("save app: %v", err)
		}
	}

	return tagFixture{openFixture: fx, notes: notes, setTags: setTags, setLabels: setLabels, retracts: retracts}
}

func (fx tagFixture) target() profile.Target {
	return profile.Target{Namespace: fx.ns, Ref: profile.RefByName("app")}
}

// setTagAs writes a tag of app as subject.
func (fx tagFixture) setTagAs(t *testing.T, subject, name string, rev int) (profile.Tag, error) {
	t.Helper()

	_, tag, err := fx.svc.SetTag(t.Context(), openActor(subject), fx.target(), profile.TagName(name), rev)

	return tag, err
}

// tagRevision answers the revision of the tag name of app, 0 when it does not
// exist.
func (fx tagFixture) tagRevision(t *testing.T, name string) int {
	t.Helper()

	_, tags, err := fx.svc.Tags(t.Context(), openActor("admin"), fx.target())
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}

	for _, tag := range tags {
		if tag.Name == profile.TagName(name) {
			return tag.Revision
		}
	}

	return 0
}

// TestSetTagRefusals is the hostile table of a tag write on the service
// layer: each refusal leaves the tag as it was, and a refusal of
// profile:open writes an audit entry with the outcome denied.
func TestSetTagRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		subject string
		tag     string
		rev     int
		want    error
		denied  bool
	}{
		{"a move of latest", "admin", "latest", 1, profile.ErrInvalid, false},
		{"a delete of latest", "admin", "latest", 0, profile.ErrInvalid, false},
		{"a name that starts with a digit", "admin", "1st", 1, profile.ErrInvalid, false},
		{"a name with a slash", "admin", "a/b", 1, profile.ErrInvalid, false},
		{"a negative revision", "admin", "stable", -1, profile.ErrInvalid, false},
		{"a revision that does not exist", "admin", "stable", 9, profile.ErrNotFound, false},
		{"a delete of a tag that does not exist", "admin", "never", 0, profile.ErrNotFound, false},
		{"a caller with no profile:write", "reader", "stable", 3, identity.ErrDenied, false},
		{"a routing change with no profile:open", "writer", "stable", 2, identity.ErrDenied, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runTagRefusal(
				t,
				tagRefusal{subject: tc.subject, tag: tc.tag, rev: tc.rev, want: tc.want, denied: tc.denied},
			)
		})
	}
}

// tagRefusal is one row of TestSetTagRefusals.
type tagRefusal struct {
	subject string
	tag     string
	rev     int
	want    error
	denied  bool
}

// runTagRefusal tags revision 1 as stable, runs the refused write of tc, and
// checks the error, the tag and, for a denial, the audit entry.
func runTagRefusal(t *testing.T, tc tagRefusal) {
	t.Helper()

	fx := newTagFixture(t)

	if _, err := fx.setTagAs(t, "admin", "stable", 1); err != nil {
		t.Fatalf("tag stable: %v", err)
	}

	before := len(fx.m.entries[fx.ns])
	calls := fx.setTags.Load()

	_, err := fx.setTagAs(t, tc.subject, tc.tag, tc.rev)
	if !errors.Is(err, tc.want) {
		t.Fatalf("SetTag error = %v, want %v", err, tc.want)
	}

	// The service refuses each row before the store: the store guard is a
	// second layer that this test does not rely on.
	if got := fx.setTags.Load(); got != calls {
		t.Errorf("Store.SetTag calls = %d, want %d: the service must refuse before the store", got, calls)
	}

	if got := fx.tagRevision(t, "stable"); got != 1 {
		t.Errorf("tag stable after the refusal = %d, want 1", got)
	}

	if !tc.denied {
		return
	}

	if _, ok := errors.AsType[*profile.RoutingError](err); !ok || !strings.Contains(err.Error(), "imports") {
		t.Errorf("SetTag error = %v, want a routing error that names imports", err)
	}

	e := lastEntry(t, fx.openFixture)
	if len(fx.m.entries[fx.ns]) != before+1 || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(identity.ActionProfileOpen) {
		t.Errorf("audit entry = %s %s, want one entry denied for profile:open", e.Action, e.Outcome)
	}
}

// TestSetTagRoutingFromEmpty shows that a new tag compares against an empty
// document: a revision with an import needs profile:open.
func TestSetTagRoutingFromEmpty(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)

	_, err := fx.setTagAs(t, "writer", "canary", 2)
	if _, ok := errors.AsType[*profile.RoutingError](err); !ok {
		t.Fatalf("new tag on a revision with an import = %v, want a routing error", err)
	}

	if _, err = fx.setTagAs(t, "admin", "canary", 2); err != nil {
		t.Fatalf("new tag with profile:open: %v", err)
	}
}

// TestSetTagRoutingFollowsAnExpression moves a tag to a revision that changes only a
// value that an export reads.
func TestSetTagRoutingFollowsAnExpression(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)
	doc := "schemaVersion: 1\nvalues: { host: one }\nexports:\n  variables: { A: \"${ values.host }\" }\n"

	for i, text := range []string{doc, strings.Replace(doc, "one", "two", 1)} {
		if _, err := saveAs(t, fx.openFixture, "admin", "app", text); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}

	if _, err := fx.setTagAs(t, "admin", "canary", 4); err != nil {
		t.Fatalf("set the tag: %v", err)
	}

	_, err := fx.setTagAs(t, "writer", "canary", 5)
	if _, ok := errors.AsType[*profile.RoutingError](err); !ok || !strings.Contains(err.Error(), "values.host") {
		t.Fatalf("move of the tag = %v, want a routing error that names values.host", err)
	}
}

// TestSetTagRoutingChecksTheProfile shows that the profile:open check of a
// tag move that changes routing is on the object of the tagged profile: a
// grant on app allows it, and a grant on another profile does not.
func TestSetTagRoutingChecksTheProfile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		openOn string
		want   error
	}{
		{name: "open on the tagged profile", openOn: "app", want: nil},
		{name: "open on another profile", openOn: "c", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newTagFixture(t)

			obj, err := profile.ObjectOf(fx.ns, mustID(t, fx.openFixture, tc.openOn))
			if err != nil {
				t.Fatalf("ObjectOf: %v", err)
			}

			fx.grants["writer "+obj.String()] = []identity.Action{open}

			_, err = fx.setTagAs(t, "writer", "canary", 2)
			if !errors.Is(err, tc.want) {
				t.Fatalf("new tag on a revision with an import: got %v, want %v", err, tc.want)
			}
		})
	}
}

// TestSetTagLifecycle creates, moves and deletes a tag with profile:write
// only, where no move is a routing change, and checks the audit entries, the
// notifications and the read of the tag.
func TestSetTagLifecycle(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)

	steps := []struct {
		rev  int
		old  string
		new  string
		word string
	}{
		{1, "", "1", "created"},
		{3, "1", "3", "moved"},
		{3, "", "", ""},
		{0, "3", "", "deleted"},
	}

	for i, step := range steps {
		before := len(fx.m.entries[fx.ns])

		if _, err := fx.setTagAs(t, "writer", "stable", step.rev); err != nil {
			t.Fatalf("step %d: SetTag(%d): %v", i, step.rev, err)
		}

		if step.word == "" {
			if len(fx.m.entries[fx.ns]) != before {
				t.Errorf("step %d: a write that changes nothing wrote an audit entry", i)
			}

			continue
		}

		checkTagStep(t, fx, step.old, step.new, step.word)
	}

	if len(fx.notes.all()) != 3 {
		t.Errorf("notifications = %d, want 3", len(fx.notes.all()))
	}

	_, _, err := fx.svc.Tag(t.Context(), openActor("reader"), fx.target(), "stable")
	if !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("Tag of a deleted tag = %v, want ErrNotFound", err)
	}

	_, latest, err := fx.svc.Tag(t.Context(), openActor("reader"), fx.target(), profile.TagLatest)
	if err != nil || latest.Revision != 3 {
		t.Errorf("Tag(latest) = %+v, %v, want revision 3", latest, err)
	}
}

// checkTagStep checks the audit entry and the notification of the newest
// change of the tag stable.
func checkTagStep(t *testing.T, fx tagFixture, old, newValue, word string) {
	t.Helper()

	e := lastEntry(t, fx.openFixture)
	if !hasTagChange(e, old, newValue) || e.Outcome != audit.OutcomeSuccess {
		t.Errorf("audit changes = %+v, want tag stable %q -> %q", e.Changes, old, newValue)
	}

	notes := fx.notes.all()
	last := notes[len(notes)-1]

	if last.Type != notify.ProfileTagChanged || !strings.Contains(last.Summary, word) ||
		last.Attributes["tag"] != "stable" || last.Validate() != nil {
		t.Errorf("notification = %+v, want a valid %s that says %q", last, notify.ProfileTagChanged, word)
	}
}

func hasTagChange(e audit.Entry, old, newValue string) bool {
	for _, c := range e.Changes {
		if c.Key != "tag stable" || c.New != newValue {
			continue
		}

		if (c.Old == nil && old == "") || (c.Old != nil && *c.Old == old) {
			return true
		}
	}

	return false
}

// TestSaveReadsTag shows that a save resolves an import of a tag to the
// revision that the tag names, and refuses a tag that was deleted.
func TestSaveReadsTag(t *testing.T) {
	t.Parallel()

	fx := newTagFixture(t)
	createOpenProfile(t, fx.openFixture, "host", importDoc())

	if _, err := saveAs(t, fx.openFixture, "admin", "host", importDoc("app@stable")); !errors.Is(err,
		profile.ErrInvalid) {
		t.Fatalf("save of an import of a tag that does not exist = %v, want ErrInvalid", err)
	}

	if _, err := fx.setTagAs(t, "admin", "stable", 1); err != nil {
		t.Fatalf("tag stable: %v", err)
	}

	r, err := saveAs(t, fx.openFixture, "admin", "host", importDoc("app@stable"))
	if err != nil || len(r.Reads) != 1 || r.Reads[0] != mustID(t, fx.openFixture, "app") {
		t.Fatalf("save of an import of app@stable = %v, %v, want a read of app", r.Reads, err)
	}
}
