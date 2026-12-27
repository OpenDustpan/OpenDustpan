package githostevent_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	errDown       = errors.New("the store is down")
	errNoDeadline = errors.New("the part has no deadline")
)

// TestPlanReviewRoutes proves that only the end of a review request starts an operation.
func TestPlanReviewRoutes(t *testing.T) {
	t.Parallel()

	for _, ended := range []bool{false, true} {
		var ev forge.Event

		ev.InstallationID, ev.RepoID, ev.Repo, ev.ReviewID, ev.DeliveryID = "101", "44", "acme/app", "7", "d-1"
		ev.Ended = ended

		req, needed, err := githostevent.PlanReview()(ev, forge.KindGitHub, apiURL)
		if err != nil || needed != ended ||
			needed && (req.Kind != githostevent.KindReviewEnded || string(req.Input) != goodHint) {
			t.Errorf("ended %t: plan = %+v, %t, %v", ended, req, needed, err)
		}
	}
}

// endedWorld is the stores of the operation, and the calls of its parts.
type endedWorld struct {
	regErr, mapErr, homeErr, partErr error
	address                          string
	owner                            namespace.Name
	ends                             []githostevent.ReviewEnd
	second, failures                 int
}

func (w *endedWorld) GetRegistration(context.Context, forge.Kind) (forge.Registration, error) {
	var r forge.Registration

	r.BaseURL = w.address

	return r, w.regErr
}

func (w *endedWorld) GetAssignment(_ context.Context, id string) (forge.Assignment, error) {
	var a forge.Assignment

	a.InstallationID, a.Namespace = id, w.owner

	return a, w.mapErr
}

func (w *endedWorld) WritableHere(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	var ns namespace.Namespace

	ns.Name = name

	return ns, w.homeErr
}

func (w *endedWorld) config() githostevent.ReviewEndedConfig {
	return githostevent.ReviewEndedConfig{
		Store: w, Namespaces: w, Logger: slog.New(slog.DiscardHandler),
		Parts: []githostevent.ReviewPart{
			func(ctx context.Context, end githostevent.ReviewEnd) error {
				if _, ok := ctx.Deadline(); !ok {
					return errNoDeadline
				}

				w.ends = append(w.ends, end)

				return w.partErr
			},
			func(context.Context, githostevent.ReviewEnd) error { w.second++; return nil },
		},
	}
}

func (w *endedWorld) run(t *testing.T, input string) error {
	t.Helper()

	r, err := githostevent.NewReviewEnded(w.config())
	if err != nil {
		t.Fatal(err)
	}

	var sc durable.StepContext

	sc.Operation.Input = []byte(input)
	sc.Operation.Failures = w.failures
	_, err = r.Kind().Steps[0].Run(t.Context(), sc)

	return err
}

// TestReviewEndedReadsTheMapAgain changes what the server knows after the delivery. An
// event that this server does not act on ends with success and runs no part.
func TestReviewEndedReadsTheMapAgain(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		change func(w *endedWorld)
		input  string
		want   error
		runs   int
	}{
		"the owner": {func(*endedWorld) {}, goodHint, nil, 1},
		"no registration": {
			func(w *endedWorld) { w.regErr = forge.ErrNoRegistration }, goodHint, nil, 0,
		},
		"a different Git host": {
			func(w *endedWorld) { w.address = "https://github.example/api/v3" }, goodHint, nil, 0,
		},
		"no owner":                 {func(w *endedWorld) { w.mapErr = forge.ErrAssignmentNotFound }, goodHint, nil, 0},
		"not the primary":          {func(w *endedWorld) { w.homeErr = namespace.ErrNotHome }, goodHint, nil, 0},
		"no namespace":             {func(w *endedWorld) { w.homeErr = namespace.ErrNotFound }, goodHint, nil, 0},
		"the registration store":   {func(w *endedWorld) { w.regErr = errDown }, goodHint, errDown, 0},
		"the map store":            {func(w *endedWorld) { w.mapErr = errDown }, goodHint, errDown, 0},
		"the namespace store":      {func(w *endedWorld) { w.homeErr = errDown }, goodHint, errDown, 0},
		"a part that fails":        {func(w *endedWorld) { w.partErr = errDown }, goodHint, errDown, 1},
		"an input that is no hint": {func(*endedWorld) {}, `{"reviewID":"7"}`, forge.ErrInvalid, 0},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var w endedWorld

			w.address, w.owner = apiURL, "acme"
			tc.change(&w)

			// One part that fails does not stop the next one.
			if err := w.run(t, tc.input); !errors.Is(err, tc.want) || len(w.ends) != tc.runs || w.second != tc.runs {
				t.Fatalf("run = %v with %d and %d calls, want %v and %d", err, len(w.ends), w.second, tc.want, tc.runs)
			}

			want := githostevent.ReviewEnd{
				Namespace: "acme",
				RepoID:    "44",
				Repo:      "acme/app",
				ReviewID:  "7",
				First:     true,
			}
			if tc.runs == 1 && w.ends[0] != want {
				t.Errorf("end = %+v, want %+v", w.ends[0], want)
			}
		})
	}
}

// TestReviewEndedEndsAtABadInput proves that an input that is not valid gets no retry.
func TestReviewEndedEndsAtABadInput(t *testing.T) {
	t.Parallel()

	var (
		w   endedWorld
		cfg durable.RunnerConfig
	)

	ended, err := githostevent.NewReviewEnded(w.config())
	if err != nil {
		t.Fatal(err)
	}

	store := durabletest.NewMem().Store()
	cfg.Store, cfg.Owner, cfg.Kinds, cfg.MaxAttempts = store, "test", []durable.KindSpec{ended.Kind()}, 3
	cfg.Logger = slog.New(slog.DiscardHandler)

	runner, err := durable.NewRunner(cfg)
	if err != nil {
		t.Fatal(err)
	}

	op, _, err := store.Start(t.Context(), durable.StartRequest{
		Key: "k", Kind: githostevent.KindReviewEnded, Version: githostevent.ReviewEndedVersion,
		Input: []byte(`{"reviewID":"7"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err = runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("RunOnce = %v", err)
	}

	if op, err = store.Get(t.Context(), op.ID); err != nil || op.State != durable.StateFailed || op.Failures != 1 {
		t.Errorf("operation = %+v, %v; want failed after one try", op, err)
	}
}

// TestReviewEndedNamesTheFirstRun gives the parts the number of the run.
func TestReviewEndedNamesTheFirstRun(t *testing.T) {
	t.Parallel()

	for failures, first := range []bool{true, false} {
		var w endedWorld

		w.address, w.owner, w.failures = apiURL, "acme", failures

		if err := w.run(t, goodHint); err != nil || len(w.ends) != 1 || w.ends[0].First != first {
			t.Errorf("run after %d failures = %v, ends %+v; want First %t", failures, err, w.ends, first)
		}
	}
}

func TestNewReviewEndedNeedsEachDependency(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(c *githostevent.ReviewEndedConfig){
		"store":      func(c *githostevent.ReviewEndedConfig) { c.Store = nil },
		"namespaces": func(c *githostevent.ReviewEndedConfig) { c.Namespaces = nil },
		"logger":     func(c *githostevent.ReviewEndedConfig) { c.Logger = nil },
		"parts":      func(c *githostevent.ReviewEndedConfig) { c.Parts = nil },
		"a part":     func(c *githostevent.ReviewEndedConfig) { c.Parts[1] = nil },
	} {
		var w endedWorld

		c := w.config()
		change(&c)

		if _, err := githostevent.NewReviewEnded(c); !errors.Is(err, githostevent.ErrConfig) {
			t.Errorf("no %s: NewReviewEnded = %v, want ErrConfig", name, err)
		}
	}
}
