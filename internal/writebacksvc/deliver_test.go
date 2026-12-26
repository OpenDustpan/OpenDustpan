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

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// errHostText is a text of the Git host that must not reach a job.
var errHostText = errors.New(canary)

func (w *delivery) runOnce() error {
	w.t.Helper()

	return w.service().RunOnce(w.t.Context())
}

// mustDeliver runs one phase and checks that the job has one commit.
func (w *delivery) mustDeliver() {
	w.t.Helper()

	if err := w.runOnce(); err != nil {
		w.t.Fatalf("RunOnce = %v", err)
	}

	if w.outcome == nil || !w.outcome.Succeeded || w.delivered == nil {
		w.t.Fatalf("outcome = %+v, delivery = %+v, want a delivery", w.outcome, w.delivered)
	}

	if w.writes != 1 {
		w.t.Fatalf("commits = %d, want 1", w.writes)
	}
}

// mustFail runs one phase and checks that the job failed with a reason that
// has want and holds no value.
func (w *delivery) mustFail(want string) {
	w.t.Helper()

	if err := w.runOnce(); err != nil {
		w.t.Fatalf("RunOnce = %v", err)
	}

	if w.outcome == nil || w.outcome.Succeeded || w.delivered != nil {
		w.t.Fatalf("outcome = %+v, delivery = %+v, want a failure", w.outcome, w.delivered)
	}

	if !strings.Contains(w.outcome.Message, want) || strings.Contains(w.outcome.Message, canary) {
		w.t.Fatalf("reason = %q, want %q and no value", w.outcome.Message, want)
	}
}

func TestDeliverOpensAReviewRequest(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.mustDeliver()

	req := w.commits[jobBranch]
	if w.heads[mainRef] != base || !req.NewBranch || req.Base != base || len(req.Changes) != 1 {
		t.Fatalf("commit = %+v, main = %s", req, w.heads[mainRef])
	}

	if got := w.files[made][file]; got != "{\n  \"size\": \""+canary+"\",\n  \"zone\": \"a\"\n}\n" {
		t.Errorf("file = %q", got)
	}

	want := job.DeliveryResult{
		Delivery: job.DeliveryReviewRequest, Commit: made, Branch: jobBranch,
		ReviewRequest: "https://forge.example/acme/infra/pull/7", MergedAt: time.Time{}, DeliveredAt: w.now,
	}
	if !w.delivered.Same(&want) || len(w.reviews) != 1 || w.reviews[0].Target != mainRef {
		t.Errorf("delivery = %+v, reviews = %+v", w.delivered, w.reviews)
	}

	if !slices.Equal(w.steps, []string{job.WriteBackStepCommit, job.WriteBackStepReview}) {
		t.Errorf("steps = %v", w.steps)
	}
}

// TestDeliverMessage shows that the message names the key, holds no value and
// ends with the trailer of the job.
func TestDeliverMessage(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.mustDeliver()

	req := w.commits[jobBranch]

	paragraphs := strings.Split(req.Message, "\n\n")
	if last := paragraphs[len(paragraphs)-1]; !strings.HasSuffix(last, "\nDustpan-Job: "+jobID) &&
		last != "Dustpan-Job: "+jobID {
		t.Errorf("last paragraph = %q", last)
	}

	if strings.Contains(req.Message, canary) || !strings.Contains(req.Message, `"size"`) ||
		req.Author != (forge.Person{Name: "Ada", Email: "42+ada@users.noreply.github.com"}) {
		t.Errorf("message = %q, author = %+v", req.Message, req.Author)
	}
}

func TestDeliverDirectPush(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Delivery = job.DeliveryDirectPush
	w.caps = forge.Capabilities{forge.CapCommit}
	w.mustDeliver()

	if w.commits[mainRef].NewBranch || w.heads[mainRef] != made || len(w.reviews) != 0 ||
		w.delivered.ReviewRequest != "" {
		t.Errorf("commit = %+v, reviews = %+v, delivery = %+v", w.commits[mainRef], w.reviews, w.delivered)
	}
}

// TestDeliverRefusesTheJob gives the deliver phase a job that the start would
// refuse, as if the start had no check.
func TestDeliverRefusesTheJob(t *testing.T) {
	t.Parallel()

	edit := func(p, key, value string) func(w *delivery) {
		return func(w *delivery) {
			w.job.Spec.Edits = []job.FileEdit{{Path: p, Keys: map[string][]byte{key: []byte(value)}}}
		}
	}
	stack := func(p, value string) func(w *delivery) {
		return func(w *delivery) {
			w.job.Spec.Unit = unitOf(w.t, "pulumi", "shop/dev")
			w.files[base]["live/Pulumi.dev.yaml"] = "config:\n  a:b:\n    secure: " + canary + "\n  a:c: 1\n"

			edit(p, "a:b", value)(w)
		}
	}

	for name, tc := range map[string]struct {
		change func(w *delivery)
		want   string
	}{
		"plan":             {func(w *delivery) { w.job.Spec.Operation = job.OperationPlan }, "apply only"},
		"runner":           {func(w *delivery) { w.job.Spec.Executor = job.ExecutorRunner }, "not write-back"},
		"no delivery":      {func(w *delivery) { w.job.Spec.Delivery = "" }, "delivery"},
		"no repository":    {func(w *delivery) { w.job.Spec.Location.Repository = "" }, "needs a repository and a branch"},
		"no base commit":   {func(w *delivery) { w.job.Spec.Location.Revision = "main" }, "base commit"},
		"no edit":          {func(w *delivery) { w.job.Spec.Edits = nil }, "1 to 64 edits"},
		"other file":       {edit("main.tf", "size", `1`), "not a config or variable file"},
		"leaves directory": {edit("../net.auto.tfvars.json", "size", `1`), "must stay in the code directory"},
		"CI directory":     {edit(".github/x.tfvars.json", "size", `1`), "CI configuration"},
		"bad key":          {edit("net.auto.tfvars.json", "a.b", `1`), "not the name of a variable"},
		"bad value":        {edit("net.auto.tfvars.json", "size", canary), "not JSON"},
		"same value":       {edit("net.auto.tfvars.json", "size", `"s"`), "nothing to commit"},
		"other stack":      {stack("Pulumi.prod.yaml", `1`), "not a config or variable file"},
		"tofu file":        {stack("net.auto.tfvars.json", `1`), "not a config or variable file"},
		"secret in file":   {stack("Pulumi.dev.yaml", `1`), "secret"},
		"secret in edit":   {stack("Pulumi.dev.yaml", `{"secure":"`+canary+`"}`), "secret"},
		"broken file":      {func(w *delivery) { w.files[base][file] = canary }, "not JSON"},
		"no push access":   {func(w *delivery) { w.caps = nil }, "no push access"},
		"no review access": {func(w *delivery) { w.caps = forge.Capabilities{forge.CapCommit} }, "no push access"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			tc.change(w)
			w.mustFail(tc.want)

			if w.writes != 0 || w.count("Commit") != 0 {
				t.Errorf("calls = %v, want no commit", w.calls)
			}
		})
	}
}

func TestDeliverChangedKey(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.heads[mainRef] = pushed
	w.files[pushed] = map[string]string{file: `{"size": "` + canary + `x", "zone": "a"}`}
	w.mustFail(`the key "size" in the file "live/net.auto.tfvars.json" changed`)

	if w.count("Commit") != 0 {
		t.Errorf("calls = %v, want no commit", w.calls)
	}

	// A change of a different key does not stop the job.
	w = newDelivery(t)
	w.heads[mainRef] = pushed
	w.files[pushed] = map[string]string{file: `{"size": "s", "zone": "b"}`}
	w.mustDeliver()
}

func TestDeliverUntrustedCommit(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Phases[0].Claims = 1
	w.untrust = true
	w.mustFail("was not made by the Git host connection")

	if w.count("Commit") != 0 || len(w.waits) != 0 {
		t.Errorf("calls = %v, waits = %v, want no commit and no retry", w.calls, w.waits)
	}

	if len(w.entries) != 1 || w.entries[0].Kind != audit.KindSecurity || w.entries[0].Outcome != audit.OutcomeDenied ||
		w.entries[0].JobID != jobID {
		t.Errorf("entries = %+v, want one security entry", w.entries)
	}

	// The job does not end before its entry exists.
	w = newDelivery(t)
	w.job.Phases[0].Claims, w.untrust, w.auditErr = 1, true, errStore

	if err := w.runOnce(); !errors.Is(err, errStore) || w.outcome != nil || w.released != 1 {
		t.Errorf("RunOnce = %v, outcome = %+v, released = %d", err, w.outcome, w.released)
	}
}

func TestDeliverWithoutAPool(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.noPool = true
	w.mustFail("no runner pool for jobs")

	if w.count("Commit") != 0 || len(w.entries) != 1 || !strings.Contains(w.entries[0].Reason, "runner.pool-required") {
		t.Errorf("calls = %v, entries = %+v", w.calls, w.entries)
	}

	// The commit exists: the pool does not matter now.
	w = newDelivery(t)
	w.job.Spec.Delivery = job.DeliveryDirectPush
	w.recordErr = errStore

	if err := w.runOnce(); !errors.Is(err, errStore) || w.released != 1 || w.outcome != nil {
		t.Fatalf("RunOnce = %v, released = %d, outcome = %+v", err, w.released, w.outcome)
	}

	w.noPool = true
	w.mustDeliver()
}

// TestDeliverRetries counts the calls and the commits when the Git host does
// not answer.
func TestDeliverRetries(t *testing.T) {
	t.Parallel()

	down := forge.Unavailable(0, "down")

	w := newDelivery(t)
	w.fail["Commit"] = []error{down, forge.Unavailable(20*time.Second, "limit"), forge.Unavailable(time.Hour, "limit")}
	w.mustDeliver()

	if want := []time.Duration{2 * time.Second, 20 * time.Second, time.Minute}; !slices.Equal(w.waits, want) {
		t.Errorf("waits = %v, want %v", w.waits, want)
	}

	for _, method := range []string{"Open", "ReadFile", "Head", "Commit", "OpenReview"} {
		w = newDelivery(t)
		w.fail[method] = []error{down, down, down, down, down, down}
		w.mustFail("did not answer after 5 tries")

		if n := w.count(method); n != 5 {
			t.Errorf("%s: calls = %d, want 5", method, n)
		}
	}

	// The Git host made the commit and lost the answer.
	w = newDelivery(t)
	w.fail["Commit"] = []error{down}
	w.after["Commit"] = func() { w.land(w.expected()) }
	w.mustDeliver()

	if w.count("Commit") != 1 {
		t.Errorf("calls = %v, want one Commit", w.calls)
	}
}

// expected returns the request that write-back sends, from a run in a copy of
// the world.
func (w *delivery) expected() forge.CommitRequest {
	w.t.Helper()

	c := newDelivery(w.t)
	c.mustDeliver()

	return c.commits[jobBranch]
}

func TestDeliverRefusedByTheHost(t *testing.T) {
	t.Parallel()

	for name, err := range map[string]error{
		"refused": forge.ErrRefused, "auth": forge.ErrAuth, "not found": forge.ErrNotFound, "conflict": forge.ErrConflict,
		"too large": forge.ErrTooLarge, "unsupported": forge.ErrUnsupported, "invalid": forge.ErrInvalid,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			w.fail["Commit"] = []error{errors.Join(err, errHostText)}
			w.mustFail("")

			if w.count("Commit") != 1 || len(w.waits) != 0 || w.outcome.Message == "" {
				t.Errorf("calls = %v, waits = %v, reason = %q", w.calls, w.waits, w.outcome.Message)
			}
		})
	}
}

// TestDeliverTakesOver stops a run after the commit, changes the Git host and
// runs the phase again. The job never gets a second commit.
func TestDeliverTakesOver(t *testing.T) {
	t.Parallel()

	for name, between := range map[string]func(w *delivery){
		"nothing changed": func(*delivery) {},
		"merged and the branch is gone": func(w *delivery) {
			w.reviews[0].State, w.reviews[0].MergedAt = forge.ReviewMerged, w.now.Add(time.Minute)
			w.heads[mainRef], w.files[pushed] = pushed, w.files[made]
			delete(w.heads, jobBranch)
		},
		"closed and the branch is gone": func(w *delivery) {
			w.reviews[0].State = forge.ReviewClosed
			delete(w.heads, jobBranch)
		},
		"the target changed": func(w *delivery) { w.reviews[0].Target = "scratch" },
		"a person opened it and merged it": func(w *delivery) {
			w.person, w.reviews[0].State, w.reviews[0].Target = true, forge.ReviewMerged, "scratch"
			delete(w.heads, jobBranch)
		},
		"a person opened it": func(w *delivery) { w.person = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			w.recordErr = errStore

			if err := w.runOnce(); !errors.Is(err, errStore) || w.released != 1 {
				t.Fatalf("RunOnce = %v, released = %d", err, w.released)
			}

			between(w)
			w.mustDeliver()

			if len(w.reviews) != 1 || w.delivered.Commit != made || w.delivered.ReviewRequest != w.reviews[0].URL {
				t.Errorf("reviews = %+v, delivery = %+v", w.reviews, w.delivered)
			}
		})
	}
}

func TestDeliverRefusesADifferentReviewRequest(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ branch, headRepo string }{
		"other branch": {"dustpan/job-2", "1"},
		"from a fork":  {jobBranch, "2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			r := w.open(tc.branch, mainRef)
			r.State, r.HeadRepoID = forge.ReviewMerged, tc.headRepo
			w.job.Phases[0].Claims, w.badFind = 1, &r
			w.mustFail("did not answer")
		})
	}
}

func TestDeliverStopsAfterTooManyClaims(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Phases[0].Claims, w.now = 10, w.now.Add(2*time.Hour)
	w.mustFail("stopped 10 times")

	if w.count("Commit") != 0 {
		t.Errorf("calls = %v, want no commit", w.calls)
	}
}

func TestDeliverCancel(t *testing.T) {
	t.Parallel()

	released := func(w *delivery) {
		w.t.Helper()

		if err := w.runOnce(); err != nil || w.released != 1 || w.outcome != nil || w.delivered != nil {
			w.t.Errorf("RunOnce = %v, released = %d, outcome = %+v", err, w.released, w.outcome)
		}
	}

	w := newDelivery(t)
	w.after["Head"] = func() { w.cancel = true }
	released(w)

	if w.count("Commit") != 0 {
		t.Errorf("calls = %v, want no commit after the cancel", w.calls)
	}

	// The cancel arrives while the commit fails: no commit, so no delivery.
	w = newDelivery(t)
	w.after["Commit"] = func() { w.cancel = true }
	w.fail["Commit"] = []error{forge.Unavailable(0, "down")}
	released(w)

	if w.count("Commit") != 1 {
		t.Errorf("calls = %v, want no second Commit after the cancel", w.calls)
	}

	// After the commit to the branch of the job, nothing opens a review
	// request.
	w = newDelivery(t)
	w.after["Commit"] = func() { w.cancel = true }
	released(w)

	if len(w.reviews) != 0 {
		t.Errorf("reviews = %+v, want none", w.reviews)
	}

	// A push cannot be undone, so the job records it.
	w = newDelivery(t)
	w.job.Spec.Delivery = job.DeliveryDirectPush
	w.after["Commit"] = func() { w.cancel = true }
	w.mustDeliver()
}

// TestDeliverLostClaim shows that a holder that lost its claim writes nothing.
func TestDeliverLostClaim(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.after["Head"] = func() { w.leaseLost = true }

	if err := w.runOnce(); !errors.Is(err, job.ErrClaimLost) || w.outcome != nil || w.released != 0 ||
		w.count("Commit") != 0 {
		t.Errorf("RunOnce = %v, outcome = %+v, released = %d, calls = %v", err, w.outcome, w.released, w.calls)
	}
}

func TestDeliverGivesBackWhenTheServerStops(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	ctx, cancel := context.WithCancel(t.Context())
	w.after["Head"] = cancel

	if err := w.service().RunOnce(ctx); err == nil || w.released != 1 || w.outcome != nil {
		t.Errorf("RunOnce = %v, released = %d, outcome = %+v", err, w.released, w.outcome)
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.noWork = true

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.service().Run(ctx)

	if err := w.runOnce(); !errors.Is(err, durable.ErrNoWork) {
		t.Errorf("RunOnce = %v, want ErrNoWork", err)
	}
}

// TestRunOnceTakesNoWorkInMaintenance checks that an installation that takes no
// writes makes no claim, because each claim counts against the job.
func TestRunOnceTakesNoWorkInMaintenance(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.readyErr = durable.ErrNoWork

	if err := w.runOnce(); !errors.Is(err, durable.ErrNoWork) || w.job.Phases[0].Claims != 0 {
		t.Fatalf("RunOnce = %v with %d claims, want ErrNoWork and no claim", err, w.job.Phases[0].Claims)
	}
}

func TestPhases(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)

	got, err := w.service().Phases(t.Context(), w.job.Spec)
	if err != nil || !slices.Equal(got, []job.PhaseKind{job.PhaseDeliver}) || w.writes != 0 {
		t.Fatalf("Phases = %v, %v", got, err)
	}

	for name, tc := range map[string]struct {
		change func(w *delivery)
		want   error
	}{
		"plan":      {func(w *delivery) { w.job.Spec.Operation = job.OperationPlan }, job.ErrUnsupported},
		"no pool":   {func(w *delivery) { w.noPool = true }, runner.ErrPoolRequired},
		"no access": {func(w *delivery) { w.caps = nil }, job.ErrInvalid},
		"no change": {func(w *delivery) { w.files[base][file] = `{"size":"` + canary + `"}` }, job.ErrInvalid},
		"bad file":  {func(w *delivery) { w.files[base][file] = canary }, job.ErrInvalid},
		"a value that nobody can show": {
			func(w *delivery) { w.files[base][file] = `{"size":{"a":1,"a":"` + canary + `"}}` }, job.ErrInvalid,
		},
		"host error": {func(w *delivery) { w.fail["ReadFile"] = []error{forge.Unavailable(0, "")} }, forge.ErrUnavailable},
		"secret": {func(w *delivery) {
			w.job.Spec.Unit = unitOf(w.t, "pulumi", "shop/dev")
			w.job.Spec.Edits = []job.FileEdit{{Path: "Pulumi.dev.yaml", Keys: map[string][]byte{"a:b": []byte(`1`)}}}
			w.files[base]["live/Pulumi.dev.yaml"] = "config:\n  a:b:\n    secure: " + canary + "\n"
		}, job.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			tc.change(w)

			got, err := w.service().Phases(t.Context(), w.job.Spec)
			if !errors.Is(err, tc.want) || got != nil || strings.Contains(err.Error(), canary) {
				t.Errorf("Phases = %v, %v, want %v and no value", got, err, tc.want)
			}

			if name == "no pool" && len(w.calls) != 1 {
				t.Errorf("calls = %v, want no call to the Git host", w.calls)
			}
		})
	}
}

// TestDeliverLargeEdit shows the limits of the texts, and that the order of the
// edits does not change the commit.
func TestDeliverLargeEdit(t *testing.T) {
	t.Parallel()

	keys := map[string][]byte{}
	for i := range 30 {
		keys[fmt.Sprintf("key_%02d", i)] = []byte(`1`)
	}

	run := func(paths ...string) forge.CommitRequest {
		w := newDelivery(t)
		w.job.Spec.Unit = unitOf(t, "opentofu", strings.Repeat("n", 100))
		w.job.Spec.Edits = nil

		for _, p := range paths {
			w.job.Spec.Edits = append(w.job.Spec.Edits, job.FileEdit{Path: p, Keys: keys})
		}

		w.mustDeliver()

		return w.commits[jobBranch]
	}

	one, two := run("a.tfvars.json", "b.tfvars.json"), run("b.tfvars.json", "a.tfvars.json")
	if one.Message != two.Message || forge.DeliveryOf(one) != forge.DeliveryOf(two) {
		t.Error("the order of the edits changes the commit")
	}

	if !strings.Contains(one.Message, "10 other keys") || strings.Contains(one.Message, "key_20") {
		t.Errorf("message = %q, want 20 keys of each file", one.Message)
	}
}

func TestTitleHasALimit(t *testing.T) {
	t.Parallel()

	project, stack := strings.Repeat("p", 100), strings.Repeat("s", 100)

	w := newDelivery(t)
	w.job.Spec.Unit = unitOf(t, "pulumi", project+"/"+stack)
	w.job.Spec.Edits = []job.FileEdit{
		{Path: "Pulumi." + stack + ".yaml", Keys: map[string][]byte{"a:b": []byte(`1`)}},
	}
	w.mustDeliver()

	title, _, _ := strings.Cut(w.commits[jobBranch].Message, "\n")
	if len(title) != 200 {
		t.Errorf("title has %d bytes, want 200", len(title))
	}
}

func TestFilesHaveATotalLimit(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Edits = nil

	files := map[string]string{}
	w.files[base] = files

	for i := range 5 {
		name := fmt.Sprintf("f%d.tfvars.json", i)
		files["live/"+name] = `{"a": "` + strings.Repeat("x", 1<<20-100) + `"}`
		w.job.Spec.Edits = append(w.job.Spec.Edits, job.FileEdit{Path: name, Keys: map[string][]byte{"b": []byte(`1`)}})
	}

	if _, err := w.service().Phases(t.Context(), w.job.Spec); !errors.Is(err, job.ErrInvalid) {
		t.Errorf("Phases = %v, want ErrInvalid", err)
	}

	w.mustFail("more than 4194304 bytes")
}

func TestReasonHasALimit(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Edits[0].Path = strings.Repeat("a", 900) + "/main.tf"
	w.mustFail("...")

	if n := len(w.outcome.Message); n > 600 {
		t.Errorf("reason has %d bytes", n)
	}
}

func TestNewNeedsEachDependency(t *testing.T) {
	t.Parallel()

	var none writebacksvc.Config
	if _, err := writebacksvc.New(none); !errors.Is(err, writebacksvc.ErrConfig) {
		t.Errorf("New = %v, want ErrConfig", err)
	}
}

// TestDeliverIgnoresOtherReviewRequests gives a takeover review requests that do
// not deliver the job. The job gets its own one.
func TestDeliverIgnoresOtherReviewRequests(t *testing.T) {
	t.Parallel()

	for name, other := range map[string]func(w *delivery){
		"open, of a person, into another branch": func(w *delivery) { w.open(jobBranch, "scratch") },
		"closed, without the commit of the job": func(w *delivery) {
			w.open(jobBranch, mainRef)
			w.reviews[0].State, w.reviews[0].Head = forge.ReviewClosed, pushed
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newDelivery(t)
			w.person, w.job.Phases[0].Claims = true, 1
			other(w)
			w.mustDeliver()

			if w.count("OpenReview") != 1 || len(w.reviews) != 2 {
				t.Errorf("reviews = %+v, want a second one", w.reviews)
			}
		})
	}
}

// TestDeliverKeepsAnUntrustedReviewCommit gives a takeover a merged review
// request with a commit that the server did not make.
func TestDeliverKeepsAnUntrustedReviewCommit(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.open(jobBranch, mainRef)
	w.reviews[0].State = forge.ReviewMerged
	w.job.Phases[0].Claims, w.untrust = 1, true
	w.mustFail("was not made by the Git host connection")

	if w.count("Commit") != 0 || len(w.entries) != 1 {
		t.Errorf("calls = %v, entries = %+v", w.calls, w.entries)
	}
}

// TestDeliverWithAnotherIntent takes over from a server that makes different
// bytes for the same edit.
func TestDeliverWithAnotherIntent(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Phases[0].Claims = 1
	w.intent = &job.DeliveryIntent{Branch: jobBranch, Changes: digest}
	w.mustFail("this version of the server")

	if w.count("Commit") != 0 {
		t.Errorf("calls = %v, want no commit", w.calls)
	}
}

// TestDeliverEndsACallThatHangs gives a Git host that never answers. Each call
// ends well before the claim does, and the job says so.
func TestDeliverEndsACallThatHangs(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newDelivery(t)
		w.hang = true
		w.fail["Head"] = slices.Repeat([]error{context.DeadlineExceeded}, 5)
		w.mustFail("did not answer after 5 tries")

		if n := w.count("Head"); n != 5 {
			t.Errorf("calls = %d, want 5", n)
		}
	})
}
