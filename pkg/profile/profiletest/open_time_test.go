package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// bubbleSleep waits on the fake clock of a synctest bubble. Each caller is in
// one, so the wait takes no real time, and the load of the machine changes
// nothing.
func bubbleSleep(d time.Duration) {
	<-time.NewTimer(d).C
}

// slowEvaluator takes a time for each expression and ignores the context, as an
// engine that cannot stop would.
type slowEvaluator struct {
	profile.Evaluator

	each  time.Duration
	spent *atomic.Int64
}

// Eval implements profile.Evaluator.
func (e slowEvaluator) Eval(ctx context.Context, source string, values map[string]any) (profile.Evaluation, error) {
	bubbleSleep(e.each)
	e.spent.Add(int64(e.each))

	out, err := e.Evaluator.Eval(context.WithoutCancel(ctx), source, values)
	if err != nil {
		return profile.Evaluation{}, fmt.Errorf("slow evaluator: %w", err)
	}

	return out, nil
}

// slowStore takes a time for each read of a profile and ignores the context.
type slowStore struct {
	profile.Store

	each  time.Duration
	spent *atomic.Int64
}

// Get implements profile.Store.
func (s slowStore) Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	bubbleSleep(s.each)
	s.spent.Add(int64(s.each))

	p, err := s.Store.Get(context.WithoutCancel(ctx), ns, ref)
	if err != nil {
		return profile.Profile{}, fmt.Errorf("slow store: %w", err)
	}

	return p, nil
}

// expressionsDoc returns a document with n expressions.
func expressionsDoc(n int) string {
	var doc strings.Builder

	doc.WriteString("schemaVersion: 1\nvalues:\n  base: 1\n")

	for i := range n {
		fmt.Fprintf(&doc, "  v%d: '${values.base}'\n", i)
	}

	return doc.String()
}

// openRootAsAdmin opens the profile root as admin.
func openRootAsAdmin(ctx context.Context, svc *profile.Service, ns namespace.Name) error {
	_, err := svc.Open(ctx, openActor("admin"), profile.OpenInput{
		Namespace: ns, Ref: profile.RefByName("root"), Paths: nil, Consumer: profile.OpenConsumerAPI, Duration: 0,
	})
	if err != nil {
		return fmt.Errorf("open root: %w", err)
	}

	return nil
}

// TestOpenStopsAtItsTimeLimit opens a profile whose expressions, or whose
// imports, take a time. The open must stop at MaxOpenTime with ErrLimit
// and one failure entry, also when the engine and the store ignore the context.
// An open below the limit succeeds.
func TestOpenStopsAtItsTimeLimit(t *testing.T) {
	t.Parallel()

	manyImports := func(n int) string {
		return "schemaVersion: 1\nimports: [" + strings.TrimSuffix(strings.Repeat("base, ", n), ", ") + "]\n"
	}

	for name, tc := range map[string]struct {
		doc  string
		each time.Duration
		want error
		// failures is the number of failure entries that the open writes.
		failures int
	}{
		"expressions above the limit": {expressionsDoc(200), time.Second, profile.ErrLimit, 1},
		"expressions below the limit": {expressionsDoc(20), time.Second, nil, 0},
		"imports above the limit":     {manyImports(32), 3 * time.Second, profile.ErrLimit, 1},
		"imports below the limit":     {manyImports(5), 3 * time.Second, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				fx := newOpenFixture(t)
				createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  region: x\n")
				createOpenProfile(t, fx, "root", tc.doc)

				var spent atomic.Int64

				svc := rebuildOpenService(t, fx, func(cfg *profile.Config) {
					cfg.Evaluator = slowEvaluator{Evaluator: cfg.Evaluator, each: tc.each, spent: &spent}
					cfg.Store = slowStore{Store: cfg.Store, each: tc.each, spent: &spent}
				})

				failures := entriesWithOutcome(fx, audit.OutcomeFailure)

				err := openRootAsAdmin(t.Context(), svc, fx.ns)
				if !errors.Is(err, tc.want) {
					t.Fatalf("open error = %v, want %v", err, tc.want)
				}

				// The reads of one import can run when the time ends.
				if took := time.Duration(spent.Load()); took > profile.MaxOpenTime+3*tc.each {
					t.Errorf("the open took %s, want at most %s", took, profile.MaxOpenTime)
				}

				if got := entriesWithOutcome(fx, audit.OutcomeFailure) - failures; got != tc.failures {
					t.Errorf("failure entries = %d, want %d", got, tc.failures)
				}
			})
		})
	}
}

// TestOpenThatTheCallerEndsIsNoLimit ends the request of the caller. The error
// is the end of the request, not ErrLimit, which would tell the person to make
// the profile smaller.
func TestOpenThatTheCallerEndsIsNoLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		fx := newOpenFixture(t)
		createOpenProfile(t, fx, "root", expressionsDoc(200))

		svc := rebuildOpenService(t, fx, func(cfg *profile.Config) {
			cfg.Evaluator = slowEvaluator{Evaluator: cfg.Evaluator, each: time.Second, spent: &atomic.Int64{}}
		})

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		err := openRootAsAdmin(ctx, svc, fx.ns)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, profile.ErrLimit) {
			t.Fatalf("open error = %v, want the end of the request and not ErrLimit", err)
		}
	})
}

// TestOpenOfLargeImportsIsFast merges imports of the largest number of leaves,
// each with values of its own. A merge that compares each leaf with each other leaf
// takes minutes, and the time limit then stops it.
func TestOpenOfLargeImportsIsFast(t *testing.T) {
	t.Parallel()

	for _, imports := range []int{8, profile.MaxImports} {
		t.Run(strconv.Itoa(imports)+" imports", func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			names := make([]string, 0, imports)

			for i := range imports {
				var doc strings.Builder

				doc.WriteString("schemaVersion: 1\nvalues:\n")

				for n := range profile.MaxLeaves {
					fmt.Fprintf(&doc, "  g%d-k%d: %d\n", i, n, n)
				}

				name := fmt.Sprintf("imp%d", i)
				createOpenProfile(t, fx, name, doc.String())
				names = append(names, name)
			}

			createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: ["+strings.Join(names, ", ")+"]\n")

			if err := openRootAsAdmin(t.Context(), fx.svc, fx.ns); err != nil {
				t.Fatalf("open: %v", err)
			}
		})
	}
}

// TestOpenMergesInTheOrderOfTheDocument sets one part of a map and removes
// another part, over a computed map of an import. The first replaces the
// computed map, so the second removes nothing from it. In the other order the
// null would remove a part of the computed map, which the open refuses.
func TestOpenMergesInTheOrderOfTheDocument(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		values string
		want   error
	}{
		"set, then remove": {"    b: 1\n    a: null\n", nil},
		"remove, then set": {"    a: null\n    b: 1\n", profile.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  db: '${ {\"a\": 1} }'\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [base]\nvalues:\n  db:\n"+tc.values)

			if err := openRootAsAdmin(t.Context(), fx.svc, fx.ns); !errors.Is(err, tc.want) {
				t.Fatalf("open error = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestOpenRemovesAMapThatHoldsAComputedMap removes a whole map with a null. A
// computed map under it goes too, because the null names no part of it.
func TestOpenRemovesAMapThatHoldsAComputedMap(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  db:\n    conn: '${ {\"a\": 1} }'\n  keep: 1\n")
	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [base]\nvalues:\n  db: null\n")

	if err := openRootAsAdmin(t.Context(), fx.svc, fx.ns); err != nil {
		t.Fatalf("open: %v", err)
	}
}

// slowDenial grants the first calls and then waits and denies.
type slowDenial struct {
	grantsFunc

	calls *atomic.Int64
	after int64
	wait  time.Duration
}

// Authorize implements identity.Authorizer.
func (a slowDenial) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, o identity.Object,
) error {
	if a.calls.Add(1) <= a.after {
		return a.grantsFunc.Authorize(ctx, p, action, o)
	}

	bubbleSleep(a.wait)

	return fmt.Errorf("%w: %s on %s", identity.ErrDenied, action, o)
}

// TestOpenDeniedAfterTheTimeLimitIsADenial ends the grant during an open, and
// the denial comes after the time limit. The entry must say denied.
func TestOpenDeniedAfterTheTimeLimitIsADenial(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		fx := newOpenFixture(t)
		createOpenProfile(t, fx, "root", "schemaVersion: 1\nvalues:\n  a: 1\n")

		svc := rebuildOpenService(t, fx, func(cfg *profile.Config) {
			cfg.Authorizer = slowDenial{
				grantsFunc: grantsFunc(fx.grants), calls: &atomic.Int64{}, after: 1,
				wait: profile.MaxOpenTime + time.Second,
			}
		})

		err := openRootAsAdmin(t.Context(), svc, fx.ns)
		if !errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrLimit) {
			t.Fatalf("open error = %v, want ErrDenied and not ErrLimit", err)
		}

		denied, failed := entriesWithOutcome(fx, audit.OutcomeDenied), entriesWithOutcome(fx, audit.OutcomeFailure)
		if denied != 1 || failed != 0 {
			t.Errorf("entries: %d denied and %d failure, want 1 and 0", denied, failed)
		}
	})
}

// errEngineStopped is the error that waitingEvaluator returns.
var errEngineStopped = errors.New("the engine stopped")

// waitingEvaluator waits for the end of the context, and then fails with an
// error of its own, as the real engine does.
type waitingEvaluator struct {
	profile.Evaluator
}

// Eval implements profile.Evaluator.
func (waitingEvaluator) Eval(ctx context.Context, _ string, _ map[string]any) (profile.Evaluation, error) {
	<-ctx.Done()

	return profile.Evaluation{}, errEngineStopped
}

// strictNamespaces refuses a read whose request ended, as a database does.
type strictNamespaces struct {
	namespace.Store
}

// GetNamespace implements namespace.Store.
func (n strictNamespaces) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	if err := ctx.Err(); err != nil {
		return namespace.Namespace{}, fmt.Errorf("read namespace: %w", err)
	}

	return n.Store.GetNamespace(ctx, name)
}

// TestOpenThatEndsDuringAnExpression ends the request, or the time of the open,
// while the engine computes. The error names the end and not a wrong
// expression, and the entry of the refusal is written.
func TestOpenThatEndsDuringAnExpression(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		request time.Duration
		want    error
	}{
		"end of the request": {5 * time.Second, context.DeadlineExceeded},
		"time limit":         {2 * profile.MaxOpenTime, profile.ErrLimit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				fx := newOpenFixture(t)
				createOpenProfile(t, fx, "root", expressionsDoc(1))

				svc := rebuildOpenService(t, fx, func(cfg *profile.Config) {
					cfg.Evaluator = waitingEvaluator{Evaluator: cfg.Evaluator}
					cfg.Namespaces = strictNamespaces{Store: cfg.Namespaces}
				})

				ctx, cancel := context.WithTimeout(t.Context(), tc.request)
				defer cancel()

				err := openRootAsAdmin(ctx, svc, fx.ns)
				if !errors.Is(err, tc.want) || errors.Is(err, profile.ErrReference) {
					t.Fatalf("open error = %v, want %v and not ErrReference", err, tc.want)
				}

				if got := entriesWithOutcome(fx, audit.OutcomeFailure); got != 1 {
					t.Errorf("failure entries = %d, want 1", got)
				}

				wantNoSession(t, fx)
			})
		})
	}
}

// TestOpenChecksTheTimeAfterTheLastStep makes the last expression pass the time
// limit. The open must not succeed.
func TestOpenChecksTheTimeAfterTheLastStep(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		fx := newOpenFixture(t)
		createOpenProfile(t, fx, "root", expressionsDoc(1))

		svc := rebuildOpenService(t, fx, func(cfg *profile.Config) {
			cfg.Evaluator = slowEvaluator{
				Evaluator: cfg.Evaluator, each: profile.MaxOpenTime + time.Second, spent: &atomic.Int64{},
			}
		})

		if err := openRootAsAdmin(t.Context(), svc, fx.ns); !errors.Is(err, profile.ErrLimit) {
			t.Fatalf("open error = %v, want ErrLimit", err)
		}

		wantNoSession(t, fx)
	})
}
