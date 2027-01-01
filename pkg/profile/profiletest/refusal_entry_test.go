package profiletest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// errNamespaceDown is what downNamespaces answers when it is down.
var errNamespaceDown = errors.New("namespace store is down")

// downNamespaces is a namespace store that fails each read when down is set.
type downNamespaces struct {
	memNamespaces

	down *atomic.Bool
}

func (n downNamespaces) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	if n.down.Load() {
		return namespace.Namespace{}, errNamespaceDown
	}

	return n.memNamespaces.GetNamespace(ctx, name)
}

// refusedCall is a request that the service refuses with an audit entry.
type refusedCall struct {
	name string
	// setup prepares the fixture while the audit store works.
	setup func(t *testing.T, fx openFixture)
	call  func(t *testing.T, fx openFixture) error
	want  error
	// action is the action that the warning of the missing entry names.
	action identity.Action
}

// revealRoot reveals revision number of root as subject.
func revealRoot(t *testing.T, fx openFixture, subject string, number int, fresh func() error) error {
	t.Helper()

	_, err := fx.svc.Read(t.Context(), openActor(subject),
		profile.Target{Namespace: fx.ns, Ref: profile.RefByName("root")},
		profile.ReadOptions{Fresh: fresh, Revision: number, Tag: "", Reveal: true})

	return err
}

// deleteProfile deletes the profile name as a caller with each action.
func deleteProfile(t *testing.T, fx openFixture, name string) error {
	t.Helper()

	return fx.svc.Delete(t.Context(), openActor("admin"),
		profile.Target{Namespace: fx.ns, Ref: profile.RefByName(profile.Name(name))},
		profile.Removal{IfLatest: 0, Reason: ""})
}

func isFresh() error { return nil }

// refusedSave returns a save of doc as root that the service refuses with
// ErrInvalid and an entry of profile:write.
func refusedSave(name, doc string) refusedCall {
	return refusedCall{
		name: name, setup: nil,
		call: func(t *testing.T, fx openFixture) error {
			t.Helper()

			_, err := saveAs(t, fx, "admin", "root", doc)

			return err
		},
		want: profile.ErrInvalid, action: write,
	}
}

// refusedChanges returns one call for each refusal of a change.
func refusedChanges() []refusedCall {
	unflag := func(t *testing.T, fx openFixture) {
		t.Helper()
		mustSaveRoot(t, fx, strings.Replace(documentOf(t, fx, "root", 1), ", $allowUntrustedPreviews: true", "", 1))
	}

	missing := profile.NewID()

	return []refusedCall{
		{
			name: "a rollback that sets a flag", setup: unflag,
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return rollbackTo(t, fx, "opener", "root", 1)
			},
			want: profile.ErrFlagChange, action: manage,
		},
		{
			name: "a save that moves a secret", setup: nil,
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				doc := swapParts(t, documentOf(t, fx, "root", 1), "read", "both", "$sealed")
				_, err := saveAs(t, fx, "writer", "root", doc)

				return err
			},
			want: identity.ErrDenied, action: open,
		},
		{
			name:  "a save that makes an import cycle",
			setup: func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				_, err := saveAs(t, fx, "admin", "b", importDoc("a"))

				return err
			},
			want: profile.ErrImportCycle, action: write,
		},
		refusedSave("a save with an import that asks for no merge",
			"schemaVersion: 1\nimports: [{ profile: a, merge: false }]\n"),
		refusedSave("a save with a flagged block that reads the environment",
			strings.Replace(guardDoc, "${ values.role }", "${ $env.region }", 1)),
		{
			name:  "a delete of a profile in use",
			setup: func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return deleteProfile(t, fx, "b")
			},
			want: profile.ErrInUse, action: manage,
		},
		{
			name: "a restore of a profile that is not deleted", setup: nil,
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				_, err := fx.svc.Restore(t.Context(), openActor("admin"), fx.ns, missing, "")

				return err
			},
			want: profile.ErrNotFound, action: manage,
		},
	}
}

// refusedReveals returns one call for each refusal of a reveal.
func refusedReveals() []refusedCall {
	return []refusedCall{
		{
			name: "a reveal with no profile:open", setup: nil,
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return revealRoot(t, fx, "writer", 0, isFresh)
			},
			want: identity.ErrDenied, action: open,
		},
		{
			name: "a reveal with no fresh sign-in", setup: nil,
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return revealRoot(t, fx, "admin", 0, nil)
			},
			want: profile.ErrFreshRequired, action: open,
		},
		{
			name: "a reveal of a retracted revision",
			setup: func(t *testing.T, fx openFixture) {
				t.Helper()
				mustSaveRoot(t, fx, importDoc())

				a := openActor("admin")
				a.By.Reason = "a leak"

				_, _, err := fx.svc.Retract(t.Context(), a,
					profile.Target{Namespace: fx.ns, Ref: profile.RefByName("root")}, 1, 2)
				if err != nil {
					t.Fatalf("retract: %v", err)
				}
			},
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return revealRoot(t, fx, "admin", 1, isFresh)
			},
			want: profile.ErrInvalid, action: open,
		},
	}
}

// TestRefusalWithNoEntryAnswersTheFault refuses requests with a working audit store,
// which writes one entry, and then with one that is down. The second answer is the
// fault with no text of the refusal, and the log holds the warning of the missing
// entry.
func TestRefusalWithNoEntryAnswersTheFault(t *testing.T) {
	t.Parallel()

	for _, tc := range append(refusedChanges(), refusedReveals()...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			lost := countLost(t, &fx, func(*profile.Config) {})

			if tc.setup != nil {
				tc.setup(t, fx)
			}

			before := refusedEntries(fx)

			refusal := tc.call(t, fx)
			if got := refusedEntries(fx) - before; got != 1 {
				t.Errorf("entries of the refusal = %d, want 1", got)
			}

			if !errors.Is(refusal, tc.want) || strings.Contains(lost.logs.String(), "refusal was not written") {
				t.Fatalf("error = %v and log %q, want %v and no warning", refusal, lost.logs.String(), tc.want)
			}

			fx.m.failAppend = true

			checkFaultAlone(
				t,
				tc.call(t, fx),
				lost.logs.String(),
				noEntry{fault: errAppend, refusal: refusal, action: tc.action},
			)
			if n := lost.count.Load(); n != 1 {
				t.Errorf("lost entries = %d, want 1", n)
			}
		})
	}
}

// lostEntries holds the log of a service and its count of lost entries.
type lostEntries struct {
	logs  *syncBuffer
	count *atomic.Int64
}

// countLost rebuilds the service of fx with a log and a count of lost entries.
func countLost(t *testing.T, fx *openFixture, tweak func(c *profile.Config)) lostEntries {
	t.Helper()

	lost := lostEntries{logs: &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}, count: &atomic.Int64{}}
	fx.svc = rebuildOpenService(t, *fx, func(c *profile.Config) {
		c.Logger = slog.New(slog.NewTextHandler(lost.logs, nil))
		tweak(c)
	}, profile.WithLostRefusalCount(func() { lost.count.Add(1) }))

	return lost
}

// TestDeniedOpenOfNoProfileWritesNoEntry denies an open of a profile that does not
// exist, for a job token and for a caller with no profile:open. The entry of an open
// names a profile, so there is none to write and none to lose.
func TestDeniedOpenOfNoProfileWritesNoEntry(t *testing.T) {
	t.Parallel()

	for name, a := range map[string]*profile.Actor{
		"job token": openJobActor("opener"), "no grant": openActor("writer"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			lost := countLost(t, &fx, func(*profile.Config) {})
			before := refusedEntries(fx)

			_, err := fx.svc.Open(t.Context(), a, profile.OpenInput{
				Namespace: fx.ns,
				Ref:       profile.RefByName("gone"),
				Paths:     nil,
				Consumer:  profile.OpenConsumerAPI,
				Duration:  0,
			})
			if !errors.Is(err, identity.ErrDenied) {
				t.Errorf("open = %v, want the denial", err)
			}

			if n := refusedEntries(fx) - before; n != 0 || lost.count.Load() != 0 {
				t.Errorf("entries = %d and lost entries = %d, want none", n, lost.count.Load())
			}
		})
	}
}

// openRootDenied opens root as a caller with no profile:open.
func openRootDenied(t *testing.T, fx openFixture) error {
	t.Helper()

	_, err := fx.svc.Open(t.Context(), openActor("writer"), profile.OpenInput{
		Namespace: fx.ns, Ref: profile.RefByName("root"), Paths: nil, Consumer: profile.OpenConsumerAPI, Duration: 0,
	})

	return err
}

// lostProfile is a store that finds a profile once and then fails.
type lostProfile struct {
	*mem

	gets *int
}

func (l lostProfile) Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	*l.gets++
	if *l.gets > 1 {
		return profile.Profile{}, errGetFault
	}

	return l.mem.Get(ctx, ns, ref)
}

// TestDeniedOpenReadsTheProfileOnce denies an open while each second read of the
// profile fails. The denial stays the answer and has its entry.
func TestDeniedOpenReadsTheProfileOnce(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Store = lostProfile{mem: fx.m, gets: new(int)}
	})

	before := refusedEntries(fx)

	if err := openRootDenied(t, fx); !errors.Is(err, identity.ErrDenied) {
		t.Errorf("open = %v, want the denial", err)
	}

	if got := refusedEntries(fx) - before; got != 1 {
		t.Errorf("entries of the denial = %d, want 1", got)
	}
}

// refusingAudit is an audit store whose fault wraps a refusal.
type refusingAudit struct {
	memAudit

	fault error
}

func (a refusingAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, fmt.Errorf("row of values.db.password: %w", a.fault)
}

// TestFaultOfAnEntryIsNoRefusal refuses a reveal while the fault of the audit store
// wraps a refusal. The answer is a fault that matches no refusal and shows no detail.
func TestFaultOfAnEntryIsNoRefusal(t *testing.T) {
	t.Parallel()

	for _, fault := range []error{
		identity.ErrDenied, profile.ErrInvalid, profile.ErrNotFound, profile.ErrConflict, profile.ErrSchemaVersion,
		profile.ErrLimit, profile.ErrProvider, profile.ErrNeverStore, profile.ErrFinal, profile.ErrReference,
		profile.ErrUnfinished, profile.ErrImportCycle, profile.ErrFreshRequired, profile.ErrInUse,
		profile.ErrDeletionProtected, profile.ErrFlagChange, profile.ErrRetracted, profile.ErrSecretVariable,
	} {
		t.Run(fault.Error(), func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Audit = refusingAudit{m: fx.m, fault: fault}
			})

			err := revealRoot(t, fx, "writer", 0, isFresh)
			if err == nil || errors.Is(err, fault) || strings.Contains(err.Error(), "password") {
				t.Errorf("reveal = %v, want a fault that is no refusal", err)
			}
		})
	}
}

// TestRefusalWithNoFenceAnswersTheFault refuses requests while the namespace store
// is down, so the entry has no fence.
func TestRefusalWithNoFenceAnswersTheFault(t *testing.T) {
	t.Parallel()

	calls := map[string]refusedCall{
		"reveal": refusedReveals()[0],
		"open":   {name: "", setup: nil, call: openRootDenied, want: identity.ErrDenied, action: open},
		"tag": {
			name: "", setup: nil,
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return moveProd(t, fx, "opener", "root", 1)
			},
			want: profile.ErrFlagChange, action: manage,
		},
	}

	for name, tc := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			down := &atomic.Bool{}
			lost := countLost(t, &fx, func(c *profile.Config) {
				c.Namespaces = downNamespaces{m: fx.m, down: down}
			})

			if tc.setup != nil {
				tc.setup(t, fx)
			}

			refusal := tc.call(t, fx)
			if !errors.Is(refusal, tc.want) {
				t.Fatalf("error = %v, want %v", refusal, tc.want)
			}

			down.Store(true)

			checkFaultAlone(
				t,
				tc.call(t, fx),
				lost.logs.String(),
				noEntry{fault: errNamespaceDown, refusal: refusal, action: tc.action},
			)
			if n := lost.count.Load(); n != 1 {
				t.Errorf("lost entries = %d, want 1", n)
			}
		})
	}
}

// refusedEntries counts the audit entries of the refusals.
func refusedEntries(fx openFixture) int {
	return entriesOf(fx, audit.OutcomeDenied) + entriesOf(fx, audit.OutcomeFailure)
}

// noEntry is a refusal whose entry has a fault.
type noEntry struct {
	fault, refusal error
	action         identity.Action
}

// checkFaultAlone checks that got is the fault with no part of the refusal, and that
// log names the action of the missing entry and shows no detail.
func checkFaultAlone(t *testing.T, got error, log string, want noEntry) {
	t.Helper()

	if !errors.Is(got, want.fault) {
		t.Fatalf("error = %v, want the fault %v", got, want.fault)
	}

	if strings.Contains(got.Error(), want.refusal.Error()) || errors.Is(got, identity.ErrDenied) ||
		errors.Is(got, profile.ErrInvalid) {
		t.Errorf("error = %v holds the refusal %v", got, want.refusal)
	}

	checkWarning(t, log)

	if !strings.Contains(log, "action="+string(want.action)) || strings.Contains(log, errNamespaceDown.Error()) {
		t.Errorf("log = %q, want the action %s and no text of the fault", log, want.action)
	}
}

// liveAudit is an audit store that fails an Append whose context ended, as a
// database does.
type liveAudit struct{ memAudit }

func (a liveAudit) Append(ctx context.Context, f namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	return a.memAudit.Append(ctx, f, e)
}

// timedOutSessions loses the namespace fence while the delete waits.
type timedOutSessions struct{ memSessions }

func (s timedOutSessions) Delete(
	ctx context.Context, _ string, _ profile.SessionOwner, f namespace.Fence, _ []audit.Entry,
) error {
	<-ctx.Done()

	s.m.mu.Lock()
	defer s.m.mu.Unlock()

	ns := s.m.namespaces[f.Namespace]
	ns.FailoverVersion++
	s.m.namespaces[f.Namespace] = ns

	return fmt.Errorf("delete: %w", ctx.Err())
}

type fencedAudit struct{ liveAudit }

func (a fencedAudit) Append(ctx context.Context, f namespace.Fence, e audit.Entry) (audit.Entry, error) {
	ns, err := (memNamespaces{m: a.m}).GetNamespace(ctx, e.Namespace)
	if err != nil {
		return audit.Entry{}, err
	}
	if f != ns.Fence() {
		return audit.Entry{}, namespace.ErrFenced
	}

	return a.liveAudit.Append(ctx, f, e)
}

func TestDeniedReadAfterDeleteTimeout(t *testing.T) {
	t.Parallel()

	fx, opened := deniedReadFixture(t)
	svc := rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Sessions = timedOutSessions{m: fx.m}
		c.Audit = fencedAudit{m: fx.m}
	})

	before := entriesWithOutcome(fx, audit.OutcomeDenied)
	synctest.Test(t, func(t *testing.T) {
		_, err := svc.ReadSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID, nil)
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("read after delete timeout = %v, want a denial", err)
		}
	})
	if got := entriesWithOutcome(fx, audit.OutcomeDenied) - before; got != 1 {
		t.Errorf("denials = %d, want one after the delete timed out", got)
	}
}

// TestClosedRequestKeepsTheRefusalEntry refuses requests whose caller closed the
// connection. The denial stays in the audit log.
func TestClosedRequestKeepsTheRefusalEntry(t *testing.T) {
	t.Parallel()

	root := profile.RefByName("root")
	calls := map[string]func(ctx context.Context, fx openFixture) error{
		"flag change": func(ctx context.Context, fx openFixture) error {
			_, _, err := fx.svc.SetTag(ctx, openActor("opener"), profile.Target{Namespace: fx.ns, Ref: root}, "prod", 1)

			return err
		},
		"save": func(ctx context.Context, fx openFixture) error {
			_, _, err := fx.svc.Save(ctx, openActor("admin"), profile.Target{Namespace: fx.ns, Ref: root},
				profile.Change{Base: 1, Document: []byte(importDoc("a")), Reason: ""})

			return err
		},
		"save of a flagged block": func(ctx context.Context, fx openFixture) error {
			_, _, err := fx.svc.Save(ctx, openActor("admin"), profile.Target{Namespace: fx.ns, Ref: root},
				profile.Change{
					Base:     1,
					Document: []byte(strings.Replace(guardDoc, "${ values.role }", "${ $env.region }", 1)), Reason: "",
				})

			return err
		},
		"save of a source": func(ctx context.Context, fx openFixture) error {
			_, _, err := fx.svc.Save(ctx, openActor("admin"), profile.Target{Namespace: fx.ns, Ref: root},
				profile.Change{Base: 1, Document: []byte(unitReadOf(goodUnit, "[a]")), Reason: ""})

			return err
		},
		"delete": func(ctx context.Context, fx openFixture) error {
			return fx.svc.Delete(ctx, openActor("admin"), profile.Target{Namespace: fx.ns, Ref: root},
				profile.Removal{IfLatest: 0, Reason: ""})
		},
		"open": func(ctx context.Context, fx openFixture) error {
			_, err := fx.svc.Open(ctx, openActor("writer"), profile.OpenInput{
				Namespace: fx.ns, Ref: root, Paths: nil, Consumer: profile.OpenConsumerAPI, Duration: 0,
			})

			return err
		},
		"reveal": func(ctx context.Context, fx openFixture) error {
			_, err := fx.svc.Read(ctx, openActor("writer"), profile.Target{Namespace: fx.ns, Ref: root},
				profile.ReadOptions{Fresh: isFresh, Revision: 0, Tag: "", Reveal: true})

			return err
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			createOpenProfile(t, fx, "a", importDoc("root"))
			fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Audit = liveAudit{m: fx.m}
			}, profile.WithUnits(memUnits{m: fx.m, err: nil}))

			before := refusedEntries(fx)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			if err := call(ctx, fx); err == nil {
				t.Fatal("the request passed, want a refusal")
			}

			if got := refusedEntries(fx) - before; got != 1 {
				t.Errorf("entries of the refusal = %d, want 1", got)
			}
		})
	}
}

// entriesOf counts the audit entries of each kind with outcome.
func entriesOf(fx openFixture, outcome audit.Outcome) int {
	fx.m.mu.Lock()
	defer fx.m.mu.Unlock()

	n := 0

	for i := range fx.m.entries[fx.ns] {
		if fx.m.entries[fx.ns][i].Outcome == outcome {
			n++
		}
	}

	return n
}

// TestRevealFailsClosedWithNoFence reveals while the namespace store is down. The
// entry has no fence, so the caller gets no secret.
func TestRevealFailsClosedWithNoFence(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	down := &atomic.Bool{}
	svc := rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Namespaces = downNamespaces{m: fx.m, down: down}
	})

	down.Store(true)

	v, err := svc.Read(t.Context(), openActor("admin"),
		profile.Target{Namespace: fx.ns, Ref: profile.RefByName("root")},
		profile.ReadOptions{Fresh: isFresh, Revision: 0, Tag: "", Reveal: true})
	if !errors.Is(err, errNamespaceDown) || len(v.Secrets) != 0 {
		t.Errorf("reveal = %d secrets, %v, want none and %v", len(v.Secrets), err, errNamespaceDown)
	}
}

// stuckAudit is an audit store that hangs until the context ends.
type stuckAudit struct{ memAudit }

func (stuckAudit) Append(ctx context.Context, _ namespace.Fence, _ audit.Entry) (audit.Entry, error) {
	<-ctx.Done()

	return audit.Entry{}, fmt.Errorf("append: %w", ctx.Err())
}

// TestStuckAuditDoesNotHoldTheAnswer refuses a reveal while the audit store
// hangs. The caller gets the fault after 5 seconds, the time that the audit log
// guide gives. With no time limit for the entry, the call never ends, and synctest
// reports the deadlock.
func TestStuckAuditDoesNotHoldTheAnswer(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Audit = stuckAudit{m: fx.m}
	})

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		late, stop := context.WithTimeout(t.Context(), 5*time.Second+time.Millisecond)
		defer stop()

		revealErr := revealRoot(t, fx, "writer", 0, isFresh)
		if !errors.Is(revealErr, context.DeadlineExceeded) || errors.Is(revealErr, identity.ErrDenied) {
			t.Errorf("reveal = %v, want only the fault of the write", revealErr)
		}

		synctest.Wait()

		if ctx.Err() == nil || late.Err() != nil {
			t.Errorf("the reveal ended after another time than 5 seconds: %v, %v", ctx.Err(), late.Err())
		}
	})
}
