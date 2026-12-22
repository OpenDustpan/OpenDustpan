package writebacksvc_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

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
	// noCommit makes the Git host say that the base commit does not exist.
	noCommit bool
}

func (w *viewWorld) Authorize(_ context.Context, _ identity.Principal, a identity.Action, o identity.Object) error {
	if o != w.job.Spec.Unit {
		w.t.Errorf("Authorize got the object %s", o)
	}

	if w.authErr != nil {
		return w.authErr
	}

	if slices.Contains(w.holds, a) {
		return nil
	}

	return fmt.Errorf("%w: %s", identity.ErrDenied, a)
}

type viewHost struct {
	host

	v *viewWorld
}

func (h viewHost) Compare(_ context.Context, _, from, to string, _ int64) (forge.Comparison, error) {
	var none forge.Comparison

	if from != base || to != base {
		h.v.t.Errorf("Compare(%s, %s)", from, to)
	}

	if err := h.v.call("Compare"); err != nil {
		return none, err
	}

	if h.v.noCommit {
		return none, forge.ErrNotFound
	}

	return none, nil
}

func (w *viewWorld) view() (writebacksvc.View, error) {
	w.t.Helper()

	v, err := writebacksvc.NewViewer(writebacksvc.ViewerConfig{
		Authorizer: w, Audit: auditor{w.delivery},
		OpenHost: func(_ context.Context, _ audit.Entry, ns namespace.Name, id string) (writebacksvc.Reader, error) {
			if ns != "acme" || id != "con-1" {
				w.t.Errorf("OpenHost(%s, %s)", ns, id)
			}

			return viewHost{host{w.delivery}, w}, w.call("Open")
		},
	})
	if err != nil {
		w.t.Fatalf("NewViewer = %v", err)
	}

	var req writebacksvc.ViewRequest

	req.Job = &w.job
	req.Principal.Subject = "ada"
	req.Entry.Subject, req.Entry.At, req.Entry.Channel = "ada", w.now, audit.ChannelAPI

	return v.View(w.t.Context(), &req)
}

func newView(t *testing.T) *viewWorld {
	t.Helper()

	return &viewWorld{
		Authorizer: nil,
		delivery:   newDelivery(t),
		holds:      []identity.Action{identity.ActionJobApprove},
		authErr:    nil,
		noCommit:   false,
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

	errRead := errors.New("read")

	for _, tt := range []struct {
		name  string
		set   func(w *viewWorld)
		want  error
		calls int
	}{
		{"a reader of the job", func(w *viewWorld) { w.holds = []identity.Action{identity.ActionJobRead} }, identity.ErrDenied, 0},
		{"a failed check", func(w *viewWorld) { w.authErr = errRead }, errRead, 0},
		{"no edits", func(w *viewWorld) { w.job.Spec.Edits = nil }, job.ErrNotFound, 0},
		{
			"a path out of the directory",
			func(w *viewWorld) { w.job.Spec.Edits[0].Path = "../x.tfvars.json" }, job.ErrInvalid, 0,
		},
		{"no audit entry", func(w *viewWorld) { w.auditErr = errRead }, errRead, 0},
		{
			"a host that is down",
			func(w *viewWorld) { w.fail["ReadFile"] = []error{forge.ErrUnavailable} }, forge.ErrUnavailable, 2,
		},
		{"a file that does not parse", func(w *viewWorld) { w.files[base][file] = `{"size": ` + canary }, job.ErrInvalid, 2},
		{
			"a base commit that is gone",
			func(w *viewWorld) { w.files, w.noCommit = nil, true }, writebacksvc.ErrBaseGone, 3,
		},
		{
			"a base commit that the host cannot read",
			func(w *viewWorld) { w.files, w.fail["Compare"] = nil, []error{forge.ErrUnavailable} }, forge.ErrUnavailable, 3,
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

// TestViewOfANewFile checks a file that the edit makes.
func TestViewOfANewFile(t *testing.T) {
	t.Parallel()

	w := newView(t)
	w.files[base] = nil

	got, err := w.view()
	if err != nil || show(got) != `net.auto.tfvars.json size >"`+canary+`" false` {
		t.Fatalf("View = %s, %v", show(got), err)
	}
}
