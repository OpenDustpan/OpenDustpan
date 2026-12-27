package profiletest_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestRefusalNeedsItsEntry refuses a write or a reveal while the audit log takes no
// entry. The caller gets the fault and never a refusal, because no entry has the
// refusal.
func TestRefusalNeedsItsEntry(t *testing.T) {
	t.Parallel()

	const (
		flagged = "schemaVersion: 1\nproviders:\n  p: { use: login/x, allowUntrustedPreviews: true }\n"
		login   = "schemaVersion: 1\nproviders:\n  p: { use: login/x }\n"
	)

	save := func(doc string) func(t *testing.T, f fixture) error {
		return func(t *testing.T, f fixture) error {
			t.Helper()

			_, _, err := f.svc.Save(t.Context(), actor("writeonly"), f.target(profile.RefByName("app")),
				profile.Change{Base: 1, Document: []byte(doc), Reason: ""})

			return err
		}
	}
	revealRetracted := func(t *testing.T, f fixture) error {
		t.Helper()

		app := f.target(profile.RefByName("app"))

		p, err := f.m.Get(t.Context(), f.ns, app.Ref)
		if err != nil {
			t.Fatalf("get app: %v", err)
		}

		f.stored(t, p.ID).revisions[0].Retracted = &profile.Retraction{
			Replacement: 2, Reason: "r", By: "admin", At: epochTime(),
		}

		_, err = f.svc.Read(t.Context(), actor("admin"), app,
			profile.ReadOptions{Revision: 1, Tag: "", Reveal: true, Fresh: func() error { return nil }})

		return err
	}
	reveal := func(subject string) func(t *testing.T, f fixture) error {
		return func(t *testing.T, f fixture) error {
			t.Helper()

			_, err := f.svc.Read(t.Context(), actor(subject), f.target(profile.RefByName("app")),
				profile.ReadOptions{Revision: 1, Tag: "", Reveal: true, Fresh: nil})

			return err
		}
	}

	for name, tc := range map[string]struct {
		doc     string
		refused func(t *testing.T, f fixture) error
		// class is the refusal that the caller gets with a working audit log.
		class error
	}{
		"a routing change": {"schemaVersion: 1\n", save(login), identity.ErrDenied},
		"a flag change":    {"schemaVersion: 1\n", save(flagged), profile.ErrFlagChange},
		"a delete in use": {"schemaVersion: 1\n", func(t *testing.T, f fixture) error {
			t.Helper()

			return f.svc.Delete(t.Context(), actor("manageonly"), f.target(profile.RefByName("app")),
				profile.Removal{IfLatest: 0, Reason: ""})
		}, profile.ErrInUse},
		"a reveal with no profile:open":    {secretDoc, reveal("reader"), identity.ErrDenied},
		"a reveal with an old sign-in":     {secretDoc, reveal("admin"), profile.ErrFreshRequired},
		"a reveal of a retracted revision": {secretDoc, revealRetracted, profile.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.createDoc(t, "app", tc.doc)
			f.createDoc(t, "user", "schemaVersion: 1\nimports: [app]\n")

			if err := tc.refused(t, f); !errors.Is(err, tc.class) {
				t.Fatalf("error = %v, want %v", err, tc.class)
			}

			f.m.failAppend = true

			if err := tc.refused(t, f); !errors.Is(err, errAppend) || errors.Is(err, tc.class) ||
				errors.Is(err, identity.ErrDenied) {
				t.Errorf("error with no audit entry = %v, want only the fault", err)
			}
		})
	}
}

// faultyGets answers err to each read of a profile after the first one.
type faultyGets struct {
	*mem

	err   error
	reads int
}

func (s *faultyGets) Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	s.reads++
	if s.reads > 1 {
		return profile.Profile{}, s.err
	}

	return s.mem.Get(ctx, ns, ref)
}

// TestRevealRefusalNeedsItsReads refuses a reveal while a read before the write of
// the audit entry has a fault. The caller gets the fault and no refusal. A namespace or
// a profile that is gone has no entry to write, so the caller gets the refusal.
func TestRevealRefusalNeedsItsReads(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createDoc(t, "app", secretDoc)

	namespaces := memNamespaces{m: f.m}

	for name, tc := range map[string]struct {
		store      profile.Store
		namespaces namespace.Store
		want       error
	}{
		"the namespace": {f.m, faultNamespaces{Store: namespaces}, errGetFault},
		"the profile":   {&faultyGets{mem: f.m, err: errCheck, reads: 0}, namespaces, errCheck},
		"a namespace that is gone": {
			f.m, memNamespaces{m: newMem()}, identity.ErrDenied,
		},
		"a profile that is gone": {
			&faultyGets{mem: f.m, err: profile.ErrNotFound, reads: 0}, namespaces, identity.ErrDenied,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc, err := profile.NewService(profile.Config{
				Store: tc.store, Namespaces: tc.namespaces, Sealer: scopedSealer{}, Audit: memAudit{m: f.m},
				Authorizer: grants{"reader": {read}}, Sessions: memSessions{m: f.m}, Evaluator: stubEvaluator{},
				Notifier: nil, Now: nil, Retention: 0, Logger: nil,
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}

			_, err = svc.Read(t.Context(), actor("reader"), f.target(profile.RefByName("app")),
				profile.ReadOptions{Revision: 1, Tag: "", Reveal: true, Fresh: nil})
			if !errors.Is(err, tc.want) ||
				errors.Is(err, identity.ErrDenied) != errors.Is(tc.want, identity.ErrDenied) {
				t.Errorf("error = %v, want only %v", err, tc.want)
			}
		})
	}
}

// TestRoutingRefusalNeedsItsNamespace refuses a routing change while the namespace
// cannot be read a second time, so the refusal has no entry.
func TestRoutingRefusalNeedsItsNamespace(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.createDoc(t, "app", "schemaVersion: 1\nproviders:\n  p: { use: login/x }\n")
	delete(f.m.namespaces, f.ns)

	_, _, err := f.svc.SetTag(t.Context(), actor("writeonly"), f.target(profile.RefByID(p.ID)), "stable", 1)
	if !errors.Is(err, namespace.ErrNotFound) || errors.Is(err, identity.ErrDenied) {
		t.Errorf("error = %v, want only the fault of the namespace", err)
	}
}

// TestNamesStayHiddenWithoutTheCheck refuses a routing change while the check of
// profile:read has a fault. The refusal stays, and it has no name.
func TestNamesStayHiddenWithoutTheCheck(t *testing.T) {
	t.Parallel()

	f, checks := newFaultyFixture(t)
	p := f.createDoc(t, "app", "schemaVersion: 1\nproviders:\n  hidden-login: { use: login/x }\n")
	checks.fail = read

	_, _, err := f.svc.SetTag(t.Context(), actor("writeonly"), f.target(profile.RefByID(p.ID)), "stable", 1)
	if _, ok := errors.AsType[*profile.RoutingError](err); !ok || strings.Contains(err.Error(), "hidden") {
		t.Errorf("error = %v, want a routing refusal with no name", err)
	}
}

// TestRollbackChecksReadsFirst rolls back to a revision with a refused read and a
// refused source. The answer is that of the read, for a caller with profile:read and
// for one without it, and only one audit entry is written.
func TestRollbackChecksReadsFirst(t *testing.T) {
	t.Parallel()

	for name, actions := range map[string][]identity.Action{
		"with profile:read": {read, write}, "without profile:read": {write},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSourceFixture(t)
			f.grants["author"] = actions
			doc := strings.Replace(unitsOf(bothSources), "schemaVersion: 1\n",
				"schemaVersion: 1\nimports: [hidden-gone]\n", 1)
			old := f.storeRevision(t, doc)
			newest := f.storeRevision(t, "schemaVersion: 1\n")
			before := len(f.m.entries[f.ns])

			_, _, err := f.svc.Rollback(t.Context(), actor("author"),
				profile.Target{Namespace: f.ns, Ref: profile.RefByName("app")}, newest, old)

			_, source := errors.AsType[*profile.SourceError](err)
			if err == nil || source || errors.Is(err, profile.ErrInvalid) != (len(actions) > 1) {
				t.Errorf("rollback = %v, want the refusal of the read", err)
			}

			if n := len(f.m.entries[f.ns]) - before; n != 1 {
				t.Errorf("new audit entries = %d, want 1", n)
			}
		})
	}
}
