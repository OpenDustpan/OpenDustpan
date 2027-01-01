package trigger_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const (
	authorID = "prn-author"
	robotID  = "prn-robot"
)

func authorTime() time.Time { return time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC) }

func authorEntry(scope namespace.Name, subject, object string) audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject, e.Object = authorTime(), scope, subject, object
	e.Action, e.SourceIP, e.UserAgent = string(trigger.SettingsAction), "192.0.2.1", "test"
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return e
}

// authorStore is a store with the namespace acme, a jobs pool, a person and a
// service principal of the namespace.
type authorStore struct {
	*sqlite.Store

	path  string
	fence namespace.Fence
}

func newAuthorStore(t *testing.T) authorStore {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	st, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: authorTime(), Name: "acme", PrimaryInstallation: "test", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	must(t, "namespace", st.CreateNamespace(t.Context(), ns))

	author := principal.Principal{
		CreatedAt: authorTime(), UpdatedAt: authorTime(), DisabledAt: time.Time{}, ID: authorID, Subject: "corp:ada",
		DisplayName: "Ada", Kind: principal.KindPerson, Source: principal.SourceOIDC, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}
	must(t, "author", st.CreatePrincipal(t.Context(), author,
		authorEntry(audit.ServerScope, "admin", principal.Ref(authorID))))

	robot := author
	robot.ID, robot.Subject, robot.Kind = robotID, "ci", principal.KindService
	robot.Source, robot.Namespace = principal.SourceLocal, "acme"
	robot = principaltest.AsNamespaceService(robot)
	must(t, "robot", st.CreateNamespacePrincipal(t.Context(), robot, ns.Fence(),
		authorEntry("acme", "admin", principal.Ref(robotID))))

	var pool runner.Pool

	pool.Namespace, pool.Name, pool.Purpose = "acme", "jobs", runner.PurposeJobs
	pool.CreatedAt, pool.UpdatedAt = authorTime(), authorTime()
	_, err = st.Runners().CreatePool(t.Context(), pool, ns.Fence(),
		[]audit.Entry{authorEntry("acme", "admin", "namespace:acme")})
	must(t, "pool", err)

	return authorStore{Store: st, path: path, fence: ns.Fence()}
}

func must(t *testing.T, step string, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}

// classify gives the author a classification, as another server would.
func (s authorStore) classify(t *testing.T) {
	t.Helper()

	db, err := sql.Open("sqlite3", "file:"+s.path)
	must(t, "open the file", err)

	for _, statement := range serviceclasstest.ClassifySQL(authorID) {
		_, err = db.ExecContext(t.Context(), statement)
		must(t, "classify", err)
	}

	must(t, "close the file", db.Close())
}

// save writes row through the method of its kind of save.
func (s authorStore) save(ctx context.Context, row trigger.Trigger) error {
	e := authorEntry("acme", row.LastSaver, "opentofu:acme/ws")

	switch {
	case row.RunAsID != "":
		check := func(context.Context, access.ReachReads) error { return nil }

		return s.Triggers().PutBound(ctx, row, s.fence, e, trigger.BindingForTest(row, check))
	default:
		return s.Triggers().Put(ctx, row, s.fence, e)
	}
}

func authorRow(id trigger.ID, kind trigger.Kind, runAs string) trigger.Trigger {
	var row trigger.Trigger

	row.ID, row.Kind, row.RunAsID, row.Enabled = id, kind, runAs, true
	row.Unit = graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws"}
	row.LastSaver, row.LastSaverID = "corp:ada", authorID

	if kind == trigger.KindSchedule {
		row.Frequency.Preset = "daily"
	}

	return row
}

// TestClassifiedAuthorSavesNoTrigger saves and replaces a trigger through each
// write of the store, before and after a classification of the author. The rows
// go straight to the store, as if the checks of the manager ran before the
// classification.
func TestClassifiedAuthorSavesNoTrigger(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]trigger.Trigger{
		"no run-as principal":                 authorRow("t1", trigger.KindReviewRequestPush, ""),
		"a schedule with no run-as principal": authorRow("t1", trigger.KindSchedule, ""),
		"a run-as principal":                  authorRow("t1", trigger.KindSchedule, robotID),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newAuthorStore(t)
			must(t, "save of a person", s.save(t.Context(), row))

			s.classify(t)

			before, err := s.List(t.Context(), "acme", audit.Page{Size: 1, Before: 0})
			must(t, "audit log", err)

			replaced, added := row, row
			replaced.Enabled, added.ID = false, "t2"

			for _, tr := range []trigger.Trigger{replaced, added} {
				wantErr(t, "save of "+string(tr.ID), s.save(t.Context(), tr), trigger.ErrSaverClassified)
			}

			got, err := s.Triggers().List(t.Context(), row.Unit)
			must(t, "list", err)

			if len(got) != 1 || got[0] != row {
				t.Errorf("triggers = %+v, want the first save alone", got)
			}

			after, err := s.List(t.Context(), "acme", audit.Page{Size: 1, Before: 0})
			must(t, "audit log", err)

			if after.Entries[0].Sequence != before.Entries[0].Sequence {
				t.Errorf("newest entry = %+v, want no entry of a refused save", after.Entries[0])
			}
		})
	}
}
