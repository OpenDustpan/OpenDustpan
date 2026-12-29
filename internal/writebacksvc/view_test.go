package writebacksvc_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/configedit"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// viewWorld is a delivery with a viewer of its edits.
type viewWorld struct {
	identity.Authorizer
	*delivery

	holds   []identity.Action
	authErr error
	// failOn is an action whose check fails with authErr. Empty means each one.
	failOn identity.Action
	// caller is the principal of each view, and slow makes a read of the host wait
	// until its context ends.
	caller identity.Principal
	slow   bool
	viewer *writebacksvc.Viewer
}

// slowHost never answers a read of a file.
type slowHost struct{ host }

func (slowHost) ReadFile(ctx context.Context, _, _, _ string, _ int64) (forge.File, error) {
	<-ctx.Done()

	return forge.File{}, fmt.Errorf("read: %w", ctx.Err())
}

func (w *viewWorld) Authorize(_ context.Context, _ identity.Principal, a identity.Action, o identity.Object) error {
	if o != w.job.Spec.Unit {
		w.t.Errorf("Authorize got the object %s", o)
	}

	if w.authErr != nil && (w.failOn == "" || w.failOn == a) {
		return w.authErr
	}

	if slices.Contains(w.holds, a) {
		return nil
	}

	return fmt.Errorf("%w: %s", identity.ErrDenied, a)
}

func (w *viewWorld) view() (writebacksvc.View, error) {
	w.t.Helper()

	if w.viewer == nil {
		w.viewer = w.newViewer()
	}

	var req writebacksvc.ViewRequest

	req.Job = &w.job
	req.Principal = w.caller
	req.Entry.Subject, req.Entry.At, req.Entry.Channel = "ada", w.now, audit.ChannelAPI

	return w.viewer.View(w.t.Context(), &req)
}

func (w *viewWorld) newViewer() *writebacksvc.Viewer {
	w.t.Helper()

	v, err := writebacksvc.NewViewer(writebacksvc.ViewerConfig{
		Authorizer: w, Audit: auditor{w.delivery}, Now: func() time.Time { return w.now },
		OpenHost: func(_ context.Context, _ audit.Entry, ns namespace.Name, id string) (writebacksvc.Reader, error) {
			if ns != w.namespace || id != w.connection {
				w.t.Errorf("OpenHost(%s, %s)", ns, id)
			}

			if w.slow {
				return slowHost{host{w.delivery}}, w.call("Open")
			}

			return host{w.delivery}, w.call("Open")
		},
	})
	if err != nil {
		w.t.Fatalf("NewViewer = %v", err)
	}

	return v
}

func newView(t *testing.T) *viewWorld {
	t.Helper()

	var caller identity.Principal

	caller.Subject, caller.Kind = "ada", identity.KindPerson

	return &viewWorld{
		Authorizer: nil, delivery: newDelivery(t), holds: []identity.Action{identity.ActionJobApprove}, authErr: nil,
		failOn: "", caller: caller, slow: false, viewer: nil,
	}
}

// show returns v as one text.
func show(v writebacksvc.View) string {
	parts := make([]string, 0, len(v.Values))
	for _, e := range v.Values {
		parts = append(parts, fmt.Sprintf("%s %s %s>%s %t", e.Path, e.Key, e.Before, e.After, e.Secret))
	}

	return strings.Join(parts, "; ")
}

// TestView checks the old and the new value of a change, a new key and a delete,
// and the one audit entry, which has no value.
func TestView(t *testing.T) {
	t.Parallel()

	for _, action := range writebacksvc.ViewActions() {
		w := newView(t)
		w.holds = []identity.Action{action}
		w.job.Spec.Edits[0].Keys["new"] = []byte("1")
		w.job.Spec.Edits[0].Keys["zone"] = []byte("null")

		got, err := w.view()
		if err != nil {
			t.Fatalf("View with %s = %v", action, err)
		}

		const f = "net.auto.tfvars.json"
		if want := f + ` new >1 false; ` + f + ` size "s">"` + canary + `" false; ` + f + ` zone "a"> false`; show(
			got,
		) != want ||
			got.BaseCommit != base {
			t.Errorf("View = %s, want %s", show(got), want)
		}

		if len(w.entries) != 1 {
			t.Fatalf("entries = %+v, want 1", w.entries)
		}

		e := w.entries[0]
		if e.Action != writebacksvc.ActionViewEdits || e.Kind != audit.KindReveal || e.Subject != "ada" ||
			e.Object != w.job.Spec.Unit.String() || strings.Contains(fmt.Sprintf("%+v", e), canary) {
			t.Errorf("entry = %+v", e)
		}
	}
}

// TestViewHidesAnEncryptedValue checks a job whose key became a secret in the
// file at its base commit.
func TestViewHidesAnEncryptedValue(t *testing.T) {
	t.Parallel()

	w := newView(t)
	w.job.Spec.Unit = unitOf(t, "pulumi", "web/prod")
	w.job.Spec.Edits = []job.FileEdit{{Path: "Pulumi.prod.yaml", Keys: map[string][]byte{"web:size": []byte("2")}}}
	w.files[base] = map[string]string{"live/Pulumi.prod.yaml": "config:\n  web:size:\n    secure: v1:" + canary + "\n"}

	got, err := w.view()
	if err != nil || show(got) != "Pulumi.prod.yaml web:size >2 true" {
		t.Fatalf("View = %s, %v", show(got), err)
	}
}

// TestViewRefuses checks that a refused view reads nothing from the Git host
// and gives no value.
func TestViewRefuses(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		set   func(w *viewWorld)
		want  error
		calls int
	}{
		{"a reader of the job", func(w *viewWorld) { w.holds = []identity.Action{identity.ActionJobRead} }, identity.ErrDenied, 0},
		{"a failed check", func(w *viewWorld) { w.authErr = errStore }, errStore, 0},
		{
			"a failed check of one action", func(w *viewWorld) {
				w.authErr, w.failOn, w.holds = errStore, identity.ActionUnitWriteBack, writebacksvc.ViewActions()
			}, errStore, 0,
		},
		{"a job token", func(w *viewWorld) { w.caller.Credential = identity.CredentialJobToken }, identity.ErrDenied, 0},
		{"no base commit", func(w *viewWorld) { w.job.Spec.Location.Revision = "main" }, job.ErrInvalid, 0},
		{"no edits", func(w *viewWorld) { w.job.Spec.Edits = nil }, job.ErrNotFound, 0},
		{
			"a path out of the directory",
			func(w *viewWorld) { w.job.Spec.Edits[0].Path = "../x.tfvars.json" }, job.ErrInvalid, 0,
		},
		{"no audit entry", func(w *viewWorld) { w.auditErr = errStore }, errStore, 0},
		{
			"a host that is down",
			func(w *viewWorld) { w.fail["ReadFile"] = []error{forge.ErrUnavailable} }, forge.ErrUnavailable, 2,
		},
		{"a file that does not parse", func(w *viewWorld) { w.files[base][file] = `{"size": ` + canary }, job.ErrInvalid, 2},
		{
			"a base commit that is gone",
			func(w *viewWorld) { w.files = nil }, writebacksvc.ErrBaseGone, 4,
		},
		{
			"a base commit that the host cannot read",
			func(w *viewWorld) { w.files, w.fail["Tree"] = nil, []error{forge.ErrUnavailable} }, forge.ErrUnavailable, 3,
		},
	} {
		w := newView(t)
		tt.set(w)

		got, err := w.view()
		if !errors.Is(err, tt.want) || got.Values != nil || strings.Contains(err.Error(), canary) ||
			len(w.calls) != tt.calls {
			t.Errorf("%s: View = %s, %v with the calls %v; want %v", tt.name, show(got), err, w.calls, tt.want)
		}
	}
}

// TestViewHasABudget checks that the views of one connection stop at the limit,
// that each view has an audit entry, and that a different connection has a budget
// of its own.
func TestViewHasABudget(t *testing.T) {
	t.Parallel()

	const most = 5

	w := newView(t)

	// next is a different job, so the view is not in memory.
	next := func() {
		w.job.ID += "a"
	}

	for range most {
		next()

		if _, err := w.view(); err != nil {
			t.Fatalf("View = %v", err)
		}
	}

	// The last view is in memory, so it needs no budget.
	if _, err := w.view(); err != nil {
		t.Errorf("the last view again = %v", err)
	}

	next()

	_, err := w.view()
	if !errors.Is(err, writebacksvc.ErrTooManyViews) || w.count("Open") != most || len(w.entries) != most+2 {
		t.Errorf("View = %v after %d calls and %d entries, want ErrTooManyViews", err, w.count("Open"), len(w.entries))
	}

	w.connection, w.job.Spec.Location.Connection = "con-2", "con-2"
	if _, err = w.view(); err != nil {
		t.Errorf("View with a different connection = %v", err)
	}

	w.connection, w.job.Spec.Location.Connection = "con-1", "con-1"
	w.now = w.now.Add(time.Minute)

	if _, err = w.view(); err != nil {
		t.Errorf("View in the next minute = %v", err)
	}
}

// TestViewKeepsTheLastViews checks that a second view of a job calls no Git host,
// and that it keeps the check of the caller and the audit entry.
func TestViewKeepsTheLastViews(t *testing.T) {
	t.Parallel()

	w := newView(t)

	first, err := w.view()
	if err != nil {
		t.Fatalf("View = %v", err)
	}

	w.now = w.now.Add(5*time.Minute - time.Second)

	again, err := w.view()
	if err != nil || show(again) != show(first) || w.count("Open") != 1 || len(w.entries) != 2 {
		t.Errorf("View again = %s, %v after %d calls and %d entries", show(again), err, w.count("Open"), len(w.entries))
	}

	holds := w.holds
	w.holds = nil

	if got, viewErr := w.view(); !errors.Is(viewErr, identity.ErrDenied) || got.Values != nil {
		t.Errorf("View without a grant = %s, %v; want ErrDenied", show(got), viewErr)
	}

	w.holds, w.auditErr = holds, errStore

	if got, viewErr := w.view(); !errors.Is(viewErr, errStore) || got.Values != nil {
		t.Errorf("View with no audit entry = %s, %v; want no value", show(got), viewErr)
	}

	// The time of the view in memory ends.
	w.auditErr, w.now = nil, w.now.Add(time.Second)

	if _, err = w.view(); err != nil || w.count("Open") != 2 {
		t.Errorf("View later = %v after %d calls, want 2 calls", err, w.count("Open"))
	}
}

// TestViewGivesCopies checks that a caller that changes its answer does not change
// the next one, for an answer from the Git host and for one from memory.
func TestViewGivesCopies(t *testing.T) {
	t.Parallel()

	w := newView(t)
	want := ""

	for i := range 3 {
		got, err := w.view()
		if err != nil {
			t.Fatalf("View = %v", err)
		}

		if want == "" {
			want = show(got)
		}

		if show(got) != want || w.count("Open") != 1 {
			t.Errorf("View %d = %s after %d calls, want %s", i, show(got), w.count("Open"), want)
		}

		clear(got.Values[0].Before)
		clear(got.Values[0].After)
	}
}

// TestViewKeepsNoOtherEdits changes one part of the job at a time under the same
// job ID, as a restore of a backup can do. No answer comes from the view of the first one.
func TestViewKeepsNoOtherEdits(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(s *job.Spec){
		"the new value":  func(s *job.Spec) { s.Edits[0].Keys["size"] = []byte("7") },
		"the commit":     func(s *job.Spec) { s.Location.Revision = strings.Repeat("e", 40) },
		"the repository": func(s *job.Spec) { s.Location.Repository = "acme/other" },
		"the unit":       func(s *job.Spec) { s.Unit = unitOf(t, "opentofu", "other") },
		"the directory":  func(s *job.Spec) { s.Location.Directory = "other" },
	} {
		w := newView(t)

		if _, err := w.view(); err != nil {
			t.Fatalf("View = %v", err)
		}

		change(&w.job.Spec)

		// The changed job can have no file at its commit. Only the read counts.
		if got, err := w.view(); w.count("Open") != 2 {
			t.Errorf("%s: View = %s, %v after %d calls, want a new read", name, show(got), err, w.count("Open"))
		}
	}
}

// TestViewMemoryHasALimit checks the number of the views in memory and the size of
// one.
func TestViewMemoryHasALimit(t *testing.T) {
	t.Parallel()

	const most = 64

	w := newView(t)
	first := w.job.ID

	// Each view uses a connection of its own, so that no budget ends.
	see := func(i int) {
		w.job.ID = job.ID(fmt.Sprintf("%s-%d", first, i))
		w.connection = fmt.Sprintf("con-%d", i)
		w.job.Spec.Location.Connection = w.connection
		w.now = w.now.Add(time.Second)

		if _, err := w.view(); err != nil {
			t.Fatalf("View %d = %v", i, err)
		}
	}

	for i := range most + 1 {
		see(i)
	}

	// The oldest one made room for the last one.
	for _, tt := range []struct{ job, calls int }{{1, most + 1}, {most, most + 1}, {0, most + 2}} {
		see(tt.job)

		if w.count("Open") != tt.calls {
			t.Errorf("View %d: %d calls, want %d", tt.job, w.count("Open"), tt.calls)
		}
	}

	w = newView(t)
	w.files = map[string]map[string]string{base: {file: `{"size": "` + strings.Repeat("a", 256<<10) + `"}`}}

	for range 2 {
		if _, err := w.view(); err != nil {
			t.Fatalf("View of a large value = %v", err)
		}
	}

	if w.count("Open") != 2 {
		t.Errorf("a large view: %d calls, want 2", w.count("Open"))
	}
}

// TestViewStopsASlowHost checks that a host that never answers does not hold the
// request.
func TestViewStopsASlowHost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newView(t)
		w.slow = true

		if _, err := w.view(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("View = %v, want DeadlineExceeded", err)
		}
	})
}

// TestViewLimitsAllFiles checks that the files of one view have a limit together.
func TestViewLimitsAllFiles(t *testing.T) {
	t.Parallel()

	w := newView(t)
	w.job.Spec.Edits = nil
	w.files[base] = map[string]string{}

	content := `{"size": "` + strings.Repeat("a", configedit.MaxFileBytes-20) + `"}`

	for i := range 4<<20/configedit.MaxFileBytes + 1 {
		name := fmt.Sprintf("f%d.auto.tfvars.json", i)
		w.job.Spec.Edits = append(
			w.job.Spec.Edits,
			job.FileEdit{Path: name, Keys: map[string][]byte{"size": []byte("1")}},
		)
		w.files[base]["live/"+name] = content
	}

	if got, err := w.view(); !errors.Is(err, job.ErrInvalid) || got.Values != nil {
		t.Errorf("View of %d files = %d values, %v; want ErrInvalid", len(w.job.Spec.Edits), len(got.Values), err)
	}
}

// TestViewShowsHiddenCharacters checks that a character that shows as nothing is
// an escape in the old and in the new value.
func TestViewShowsHiddenCharacters(t *testing.T) {
	t.Parallel()

	w := newView(t)
	w.files = map[string]map[string]string{base: {file: "{\"size\": \"a\u202eb\"}"}}
	w.job.Spec.Edits[0].Keys["size"] = []byte("\"c\u200bd\"")

	got, err := w.view()
	if err != nil || show(got) != `net.auto.tfvars.json size "a\u202eb">"c\u200bd" false` {
		t.Fatalf("View = %s, %v", show(got), err)
	}
}

// TestViewOfAService checks the kind of the audit entry of a caller that is no
// person.
func TestViewOfAService(t *testing.T) {
	t.Parallel()

	w := newView(t)
	w.caller.Kind = identity.KindWorkload

	if _, err := w.view(); err != nil || len(w.entries) != 1 || w.entries[0].Kind != audit.KindToolOperation {
		t.Fatalf("View = %v with the entries %+v", err, w.entries)
	}
}

// TestViewOfANewFile checks a file that the edit makes.
func TestViewOfANewFile(t *testing.T) {
	t.Parallel()

	w := newView(t)
	w.files[base] = map[string]string{}

	got, err := w.view()
	if err != nil || show(got) != `net.auto.tfvars.json size >"`+canary+`" false` {
		t.Fatalf("View = %s, %v", show(got), err)
	}
}
