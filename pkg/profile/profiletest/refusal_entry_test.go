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

// refusedChanges returns one call for each refusal of a change whose answer stays
// the refusal when its entry has a fault. A save that the checks of its reads
// refuse answers the fault: TestSaveRefusalNeedsItsEntry covers it.
func refusedChanges() []refusedCall {
	unflag := func(t *testing.T, fx openFixture) {
		t.Helper()
		mustSaveRoot(t, fx, strings.Replace(documentOf(t, fx, "root", 1), ", $allowUntrustedPreviews: true", "", 1))
	}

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
			name:  "a delete of a profile in use",
			setup: func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			call: func(t *testing.T, fx openFixture) error {
				t.Helper()

				return deleteProfile(t, fx, "b")
			},
			want: profile.ErrInUse, action: manage,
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

// TestRefusalHidesTheFaultOfItsEntry refuses requests while the audit store is
// down. The answer is the text of the same refusal with a working store, and
// the log holds the warning of the missing entry.
func TestRefusalHidesTheFaultOfItsEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range append(refusedChanges(), refusedReveals()...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
			fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Logger = slog.New(slog.NewTextHandler(logs, nil))
			})

			if tc.setup != nil {
				tc.setup(t, fx)
			}

			want := tc.call(t, fx)
			if !errors.Is(want, tc.want) || strings.Contains(logs.String(), "refusal was not written") {
				t.Fatalf("error = %v and log %q, want %v and no warning", want, logs.String(), tc.want)
			}

			fx.m.failAppend = true

			got := tc.call(t, fx)

			checkRefusalAlone(t, got, want, logs.String(), tc.action)
		})
	}
}

// TestRefusedReadLogsItsMissingEntry saves an import cycle while the audit store
// or the namespace store is down. The caller gets the fault, and the log holds the
// warning of the missing entry, because the answer does not name the refusal.
func TestRefusedReadLogsItsMissingEntry(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]error{"entry": errAppend, "namespace": errNamespaceDown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newGuardFixture(t)
			chain(t, fx, "a", "b")

			logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
			down := &atomic.Bool{}
			fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Namespaces = downNamespaces{m: fx.m, down: down}
				c.Logger = slog.New(slog.NewTextHandler(logs, nil))
			})

			fx.m.failAppend = name == "entry"
			down.Store(name == "namespace")

			_, err := saveAs(t, fx, "admin", "b", importDoc("a"))
			if !errors.Is(err, want) || errors.Is(err, profile.ErrImportCycle) {
				t.Errorf("save = %v, want only the fault %v", err, want)
			}

			checkWarning(t, logs.String())

			if !strings.Contains(logs.String(), "action="+string(write)+" outcome="+string(audit.OutcomeFailure)) {
				t.Errorf("log = %q, want the action and the outcome of the refusal", logs.String())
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

// TestRefusalHidesTheFaultOfItsNamespace refuses requests while the namespace store
// is down, so the entry has no fence.
func TestRefusalHidesTheFaultOfItsNamespace(t *testing.T) {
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
			logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
			down := &atomic.Bool{}
			fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Namespaces = downNamespaces{m: fx.m, down: down}
				c.Logger = slog.New(slog.NewTextHandler(logs, nil))
			})

			if tc.setup != nil {
				tc.setup(t, fx)
			}

			want := tc.call(t, fx)
			if !errors.Is(want, tc.want) {
				t.Fatalf("error = %v, want %v", want, tc.want)
			}

			down.Store(true)

			got := tc.call(t, fx)

			checkRefusalAlone(t, got, want, logs.String(), tc.action)
		})
	}
}

// checkRefusalAlone checks that got is the refusal want with no fault, and that
// log names the action of the missing entry and shows no detail.
func checkRefusalAlone(t *testing.T, got, want error, log string, action identity.Action) {
	t.Helper()

	if got == nil || got.Error() != want.Error() {
		t.Errorf("error = %v, want only %v", got, want)
	}

	if errors.Is(got, errAppend) || errors.Is(got, errNamespaceDown) {
		t.Errorf("error = %v holds the fault of the entry", got)
	}

	checkWarning(t, log)

	if !strings.Contains(log, "action="+string(action)) || strings.Contains(log, errNamespaceDown.Error()) {
		t.Errorf("log = %q, want the action %s and no text of the fault", log, action)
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
		"delete": func(ctx context.Context, fx openFixture) error {
			return fx.svc.Delete(ctx, openActor("admin"), profile.Target{Namespace: fx.ns, Ref: root},
				profile.Removal{IfLatest: 0, Reason: ""})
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
			})

			refused := func() int {
				return entriesOf(fx, audit.OutcomeDenied) + entriesOf(fx, audit.OutcomeFailure)
			}
			before := refused()

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			if err := call(ctx, fx); err == nil {
				t.Fatal("the request passed, want a refusal")
			}

			if got := refused() - before; got != 1 {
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

// TestStuckAuditDoesNotHoldTheRefusal refuses a reveal while the audit store
// hangs. The caller gets the refusal. With no time limit for the entry, the call
// never ends, and synctest reports the deadlock.
func TestStuckAuditDoesNotHoldTheRefusal(t *testing.T) {
	t.Parallel()

	fx := newGuardFixture(t)
	fx.svc = rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Audit = stuckAudit{m: fx.m}
	})

	synctest.Test(t, func(t *testing.T) {
		if err := revealRoot(t, fx, "writer", 0, isFresh); !errors.Is(err, identity.ErrDenied) {
			t.Errorf("reveal = %v, want a denial", err)
		}
	})
}
