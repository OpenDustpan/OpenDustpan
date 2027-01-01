package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/limittest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// limitedFixture holds seven live profiles, p0 to p6. A limit forbids the read of p2, p3 and p6: a hidden row lies at
// the end of a page of two,
// at the start of the next one and at the end of the list.
type limitedFixture struct {
	fixture

	limit identity.Authorizer
	ids   map[string]profile.ID
}

func newLimitedFixture(t *testing.T, broken string) limitedFixture {
	t.Helper()

	f := limitedFixture{fixture: newFixture(t), limit: nil, ids: map[string]profile.ID{}}

	for i := range 7 {
		name := fmt.Sprintf("p%d", i)

		p, _, err := f.svc.Create(t.Context(), actor("writer"), f.ns, newProfileInput(name, "schemaVersion: 1\n", ""))
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}

		f.ids[name] = p.ID

		// Every profile has the value all, and one value of its own.
		_, _, err = f.svc.UpdateLabels(t.Context(), actor("writer"), f.target(profile.RefByID(p.ID)),
			map[string]*string{"env": new("all"), "own": new(name), "key-" + name: new("x")})
		if err != nil {
			t.Fatalf("label %s: %v", name, err)
		}
	}

	object := func(name string) string {
		obj, err := profile.ObjectOf(f.ns, f.ids[name])
		if err != nil {
			t.Fatalf("object of %s: %v", name, err)
		}

		return obj.String()
	}

	hidden := make([]string, 0, 3)
	for _, name := range []string{"p2", "p3", "p6"} {
		hidden = append(hidden, `resource == OpenDustpan::Object::"`+object(name)+`"`)
	}

	limit := limittest.Limit{
		InHidden: nil, Broken: "", Purged: "", Actions: []string{string(read)},
		Policy: `forbid (principal, action == OpenDustpan::Action::"profile:read", resource) when { ` +
			strings.Join(hidden, " || ") + ` };`,
	}
	if broken != "" {
		limit.Broken = object(broken)
	}

	f.limit = limittest.New(t, grants{"reader": {read}}, limit).Authorizer

	return f.onStore(t, f.m)
}

// onStore returns f with its service on store, under the limit of f.
func (f limitedFixture) onStore(t *testing.T, store profile.Store) limitedFixture {
	t.Helper()

	svc, err := profile.NewService(profile.Config{
		Store: store, Namespaces: memNamespaces{m: f.m}, Sealer: scopedSealer{}, Audit: memAudit{m: f.m},
		Authorizer: f.limit,
		Sessions:   memSessions{m: f.m}, Evaluator: stubEvaluator{}, Notifier: nil, Now: nil, Retention: 0, Logger: nil,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	f.svc = svc

	return f
}

// deleteAll marks each profile as deleted, and returns f.
func (f limitedFixture) deleteAll() limitedFixture {
	for _, id := range f.ids {
		if p := f.m.profiles[id]; p != nil {
			p.deleted = true
		}
	}

	return f
}

// page is one page of names, with the name in the cursor of the next page, or empty.
type page struct {
	names []string
	next  string
}

// livePages walks the list of the live profiles in pages of two.
func (f limitedFixture) livePages(t *testing.T) ([]page, error) {
	t.Helper()

	var out []page

	q := profile.Filter{Namespace: f.ns, Folder: "", After: "", Limit: 2}

	for range 10 {
		got, err := f.svc.List(t.Context(), actor("reader"), q)
		if err != nil {
			return out, err
		}

		pg := page{names: nil, next: string(got.Next)}
		for i := range got.Profiles {
			pg.names = append(pg.names, string(got.Profiles[i].Name))
		}

		out = append(out, pg)

		if got.Next == "" {
			break
		}

		q.After = got.Next
	}

	return out, nil
}

// deletedPages walks the list of the deleted profiles in pages of two.
func (f limitedFixture) deletedPages(t *testing.T) ([]page, error) {
	t.Helper()

	var out []page

	q := profile.DeletedFilter{Namespace: f.ns, After: profile.DeletedCursor{Name: "", ID: ""}, Limit: 2}

	for range 10 {
		got, err := f.svc.ListDeleted(t.Context(), actor("reader"), q)
		if err != nil {
			return out, err
		}

		pg := page{names: nil, next: ""}
		for i := range got.Profiles {
			pg.names = append(pg.names, string(got.Profiles[i].Name))
		}

		if got.Next == nil {
			return append(out, pg), nil
		}

		pg.next, q.After = string(got.Next.Name), *got.Next
		out = append(out, pg)
	}

	return out, nil
}

// TestProfileListsHideALimitedProfile proves that no page and no cursor names a profile
// whose read an access limit forbids, and that the last page has no cursor when only
// hidden profiles follow it.
func TestProfileListsHideALimitedProfile(t *testing.T) {
	t.Parallel()

	want := []page{{names: []string{"p0", "p1"}, next: "p1"}, {names: []string{"p4", "p5"}, next: ""}}
	same := func(a, b page) bool { return a.next == b.next && slices.Equal(a.names, b.names) }

	live, err := newLimitedFixture(t, "").livePages(t)
	if err != nil || !slices.EqualFunc(live, want, same) {
		t.Errorf("live profiles = %v, %v, want %v", live, err, want)
	}

	deleted, err := newLimitedFixture(t, "").deleteAll().deletedPages(t)
	if err != nil || !slices.EqualFunc(deleted, want, same) {
		t.Errorf("deleted profiles = %v, %v, want %v", deleted, err, want)
	}
}

// TestLabelKeysHideALimitedProfile proves that the label keys of a namespace hold no key
// and no value that only a hidden profile has.
func TestLabelKeysHideALimitedProfile(t *testing.T) {
	t.Parallel()

	got, err := newLimitedFixture(t, "").svc.LabelKeys(t.Context(), actor("reader"), "acme")

	const want = "[{env [all]} {key-p0 [x]} {key-p1 [x]} {key-p4 [x]} {key-p5 [x]} {own [p0 p1 p4 p5]}]"
	if err != nil || fmt.Sprint(got) != want {
		t.Errorf("label keys = %v, %v, want %s", got, err, want)
	}
}

// TestProfileListsFailClosed proves that a list gives an error and no profile when the
// server cannot ask the access limits for one profile, or when the caller has no grant.
func TestProfileListsFailClosed(t *testing.T) {
	t.Parallel()

	f := newLimitedFixture(t, "p1")

	if pages, err := f.livePages(t); !errors.Is(err, limittest.ErrBroken) || len(pages) != 0 {
		t.Errorf("live profiles = %v, %v, want the error only", pages, err)
	}

	if keys, err := f.svc.LabelKeys(t.Context(), actor("reader"), f.ns); !errors.Is(err, limittest.ErrBroken) ||
		len(keys) != 0 {
		t.Errorf("label keys = %v, %v, want the error only", keys, err)
	}

	gone := newLimitedFixture(t, "p1").deleteAll()
	if pages, err := gone.deletedPages(t); !errors.Is(err, limittest.ErrBroken) || len(pages) != 0 {
		t.Errorf("deleted profiles = %v, %v, want the error only", pages, err)
	}

	if _, err := f.svc.LabelKeys(t.Context(), actor("nobody"), f.ns); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("label keys with no grant: %v, want ErrDenied", err)
	}
}

// deleteDuringRead is a store that deletes the profile gone when a caller reads its
// labels, as a concurrent delete does.
type deleteDuringRead struct {
	*mem

	gone profile.ID
}

func (d deleteDuringRead) Labels(ctx context.Context, ns namespace.Name, id profile.ID) ([]profile.Label, error) {
	if id == d.gone {
		return nil, fmt.Errorf("labels of %s: %w", id, profile.ErrNotFound)
	}

	return d.mem.Labels(ctx, ns, id)
}

// TestLabelKeysSurviveADelete proves that a profile that a concurrent delete removes does
// not fail the label keys, and gives none.
func TestLabelKeysSurviveADelete(t *testing.T) {
	t.Parallel()

	f := newLimitedFixture(t, "")
	f = f.onStore(t, deleteDuringRead{mem: f.m, gone: f.ids["p1"]})

	got, err := f.svc.LabelKeys(t.Context(), actor("reader"), f.ns)

	const want = "[{env [all]} {key-p0 [x]} {key-p4 [x]} {key-p5 [x]} {own [p0 p4 p5]}]"
	if err != nil || fmt.Sprint(got) != want {
		t.Errorf("label keys = %v, %v, want %s", got, err, want)
	}
}

// TestLabelKeysReadEachPage proves that the label keys hold the labels of a profile after
// the first page of the read, and not those of a hidden profile.
func TestLabelKeysReadEachPage(t *testing.T) {
	t.Parallel()

	f := newLimitedFixture(t, "")

	// a000 to a249 sort before p0, so each profile with a label is on the second page.
	for i := range 250 {
		addReader(t, f.fixture, fmt.Sprintf("a%03d", i), f.ids["p0"])
	}

	got, err := f.svc.LabelKeys(t.Context(), actor("reader"), f.ns)

	const want = "[{env [all]} {key-p0 [x]} {key-p1 [x]} {key-p4 [x]} {key-p5 [x]} {own [p0 p1 p4 p5]}]"
	if err != nil || fmt.Sprint(got) != want {
		t.Errorf("label keys = %v, %v, want %s", got, err, want)
	}
}
