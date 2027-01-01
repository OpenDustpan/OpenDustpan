package writebacksvc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const unknownPush = `its commit can be on the branch. Search the branch for the trailer "Dustpan-Job: ` + jobID + `"`

func down(n int) []error { return slices.Repeat([]error{forge.Unavailable(0, "down")}, n) }

func newPush(t *testing.T) *delivery {
	t.Helper()

	w := newDelivery(t)
	w.job.Spec.Delivery = job.DeliveryDirectPush

	return w
}

// mustRelease runs one phase and checks that the job goes back with no end.
func (w *delivery) mustRelease() {
	w.t.Helper()

	if err := w.runOnce(); err != nil || w.released != 1 || w.outcome != nil || w.delivered != nil {
		w.t.Fatalf("RunOnce = %v, released = %d, outcome = %+v; want a release", err, w.released, w.outcome)
	}
}

// mustEndWithoutPush runs one phase of a canceled job and checks that the run said that its push
// made no commit.
func (w *delivery) mustEndWithoutPush(cause job.NoPushCause) {
	w.t.Helper()

	if err := w.runOnce(); err != nil || w.noPush != cause || w.released != 0 || w.outcome != nil || w.writes != 0 {
		w.t.Fatalf("RunOnce = %v, no push = %q, released = %d, outcome = %+v; want the cause %q", err, w.noPush,
			w.released, w.outcome, cause)
	}
}

// TestDeliverCancelBetweenTries cancels the job after a search found no commit.
// The next try must not write.
func TestDeliverCancelBetweenTries(t *testing.T) {
	t.Parallel()

	for _, d := range []job.Delivery{job.DeliveryDirectPush, job.DeliveryReviewRequest} {
		w := newDelivery(t)
		w.job.Spec.Delivery = d
		w.fail["Commit"] = down(1)
		w.after["FindCommit"] = func() { w.cancel = true }
		w.mustRelease()

		if w.count("Commit") != 1 || w.writes != 0 {
			t.Errorf("%s: calls = %v, want no second Commit", d, w.calls)
		}
	}

	// The cancel arrives while the Git host refuses to open the review request.
	r := newDelivery(t)
	r.fail["OpenReview"] = down(1)
	r.after["OpenReview"] = func() { r.cancel = true }
	r.mustRelease()

	if r.count("OpenReview") != 1 {
		t.Errorf("calls = %v, want no second OpenReview", r.calls)
	}

	// The cancel arrives after the record of the intent.
	w := newPush(t)
	w.afterIntent = func() { w.cancel = true }
	w.mustEndWithoutPush(job.NoPushNotSent)

	if w.count("Commit") != 0 {
		t.Errorf("calls = %v, want no Commit", w.calls)
	}
}

// TestDeliverUnknownPush loses the answer of a push and each answer of the
// search. The job must not say that the edit is safe to send again.
func TestDeliverUnknownPush(t *testing.T) {
	t.Parallel()

	for _, find := range [][]error{down(5), refusedToken(2), {forge.ErrTooLarge}} {
		w := newPush(t)
		w.fail["Commit"], w.fail["FindCommit"] = down(1), find
		w.after["Commit"] = func() { w.writes++ }
		w.mustFail(unknownPush)
	}

	// The next claim knows the push from the intent of the job.
	w := newPush(t)
	w.job.Intent = &job.DeliveryIntent{Branch: mainRef, Changes: digest}
	w.fail["Open"] = []error{forge.ErrAuth}
	w.mustFail(unknownPush)

	// A review request has a branch of its own, and the cleanup deletes it.
	w = newDelivery(t)
	w.fail["Commit"], w.fail["FindCommit"] = down(1), down(5)
	w.mustFail("did not answer after 5 tries")

	// Each search says that no commit exists. The Git host can still make the one
	// of the last call.
	w = newPush(t)
	w.fail["Commit"] = down(5)
	w.mustFail(unknownPush)

	// A clear refusal after a lost answer does not tell what the first call did.
	w = newPush(t)
	w.fail["Commit"] = append(down(1), forge.ErrRefused)
	w.mustFail(unknownPush)

	// The Git host refused the push, so there is no commit.
	w = newPush(t)
	w.fail["Commit"] = []error{forge.ErrRefused}
	w.mustFail("refused the write")
}

// TestDeliverTakeoverDuringAPush takes over while the push of the earlier claim
// is on its way. The push lands after the first search.
func TestDeliverTakeoverDuringAPush(t *testing.T) {
	t.Parallel()

	earlier := newPush(t)
	earlier.mustDeliver()

	takeover := func(age time.Duration) *delivery {
		w := newPush(t)

		var begun job.StepRecord

		begun.Name, begun.StartedAt = job.WriteBackStepCommit, w.now.Add(-age)
		w.job.Phases[0].Steps = []job.StepRecord{begun}
		w.job.Intent = &job.DeliveryIntent{Branch: mainRef, Changes: digest}

		return w
	}

	// The last call of the earlier claim can start long after the begin of the
	// step.
	for _, age := range []time.Duration{time.Second, 6 * time.Minute, 29 * time.Minute} {
		w := takeover(age)
		w.after["Head"] = func() { w.land(earlier.commits[mainRef]) }
		w.mustDeliver()

		if w.count("Commit") != 0 {
			t.Errorf("calls after %s = %v, want no second Commit", age, w.calls)
		}
	}

	// The Git host stops before the second search, so the job ends. The audit log
	// has the refusal of the checks.
	down := takeover(time.Second)
	down.noPool = true
	down.after["RequireJobPool"] = func() {
		down.fail["FindCommit"] = slices.Repeat([]error{forge.ErrUnavailable}, 5)
	}
	down.mustFail(unknownPush)

	if len(down.entries) != 1 || !strings.Contains(down.entries[0].Reason, "runner.pool-required") {
		t.Errorf("entries = %+v, want the refusal", down.entries)
	}

	// After an error of a store, the next claim makes the checks again.
	broken := takeover(time.Second)
	broken.noPool = true
	broken.after["RequireJobPool"] = func() { broken.fail["FindCommit"] = []error{errStore} }

	if err := broken.runOnce(); !errors.Is(err, errStore) || broken.released != 1 || broken.outcome != nil {
		t.Errorf("RunOnce = %v, released = %d, outcome = %+v", err, broken.released, broken.outcome)
	}

	// The push does not land before the checks fail. It can land later.
	w := takeover(time.Second)
	w.fail["Head"] = []error{forge.ErrRefused}
	w.mustFail(unknownPush)

	// An old push does not land any more.
	w = takeover(time.Hour)
	w.fail["Head"] = []error{forge.ErrRefused}
	w.mustFail("refused the write")
}

// TestDeliverPushWithNoRecord makes the push, and then the store refuses the
// record of it. The reason names the trailer.
func TestDeliverPushWithNoRecord(t *testing.T) {
	t.Parallel()

	for _, err := range []error{job.ErrInvalid, job.ErrConflict} {
		w := newPush(t)
		w.recordErr = err
		w.mustFail(unknownPush)
	}

	// The last claim finds the push of an earlier claim.
	w := newPush(t)
	w.recordErr = errStore

	if err := w.runOnce(); !errors.Is(err, errStore) || w.released != 1 {
		t.Fatalf("RunOnce = %v, released = %d", err, w.released)
	}

	w.job.Phases[0].Claims, w.now, w.recordErr = 10, w.now.Add(2*time.Hour), errStore
	w.mustFail(unknownPush)
}

// TestDeliverLimitsEachCall checks that no call of a store runs with no time
// limit, because a store that hangs would hold the loop.
func TestDeliverLimitsEachCall(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.needsLimit = true
	w.mustDeliver()

	w = newDelivery(t)
	w.needsLimit, w.noPool = true, true
	w.mustFail("no runner pool")
}

// TestDeliverUnknownPushAfterACancel releases the job, so it ends as canceled
// and the job store adds the trailer to the reason.
func TestDeliverUnknownPushAfterACancel(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.fail["Commit"], w.fail["FindCommit"] = down(1), down(5)
	w.after["Commit"] = func() { w.cancel = true }
	w.mustRelease()

	if w.count("FindCommit") != 5 {
		t.Errorf("calls = %v, want 5 searches after the cancel", w.calls)
	}

	// The search after the cancel finds the push.
	w = newPush(t)
	w.fail["Commit"] = down(1)
	w.after["Commit"] = func() {
		c := newPush(t)
		c.mustDeliver()
		w.land(c.commits[mainRef])
		w.cancel = true
	}
	w.mustDeliver()

	// An untrusted commit stays a failure with its audit entry.
	w = newPush(t)
	w.fail["Commit"], w.untrust = down(1), true
	w.after["Commit"] = func() { w.cancel = true }
	w.mustFail("was not made by the Git host connection")

	if len(w.entries) != 1 {
		t.Errorf("entries = %+v, want 1", w.entries)
	}
}

// TestDeliverKeepsARecordedDelivery takes over after the record of the delivery.
// The Git host does not answer any more, and the job still succeeds.
func TestDeliverKeepsARecordedDelivery(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Delivery = &job.DeliveryResult{
		Delivery: job.DeliveryReviewRequest, Commit: made, Branch: jobBranch, ReviewRequest: "u", MergedAt: time.Time{},
		DeliveredAt: w.now,
	}
	w.fail["Open"] = []error{forge.ErrAuth}

	if err := w.runOnce(); err != nil || w.outcome == nil || !w.outcome.Succeeded || len(w.calls) != 0 {
		t.Fatalf("RunOnce = %v, outcome = %+v, calls = %v", err, w.outcome, w.calls)
	}
}

// TestDeliverMissingFile gives answers of "not found" for a file that is there.
// An edit must never replace the other keys of the file.
func TestDeliverMissingFile(t *testing.T) {
	t.Parallel()

	missing := []error{forge.ErrNotFound}

	w := newPush(t)
	w.fail["ReadFile"] = missing
	w.mustDeliver()

	if got := w.files[made][file]; !strings.Contains(got, "zone") || len(w.waits) != 1 {
		t.Errorf("file = %q after the waits %v, want one new try and each key", got, w.waits)
	}

	w = newPush(t)
	w.fail["ReadFile"] = slices.Repeat(missing, 5)
	w.mustFail("did not answer")

	w = newPush(t)
	w.fail["ReadFile"], w.kinds = missing, map[string]forge.TreeKind{"net.auto.tfvars.json": forge.TreeSymlink}
	w.mustFail("is not a regular file")

	w = newPush(t)
	w.files[base] = map[string]string{"live": "a file"}
	w.mustFail("is not a regular file")

	w = newPush(t)
	w.files = nil
	w.mustFail("does not have the repository")

	w = newPush(t)
	w.fail["ReadFile"], w.fail["Tree"] = missing, []error{forge.ErrTooLarge}
	w.mustFail("has more than 1000 entries")

	for _, files := range []map[string]string{{}, {"live/main.tf": ""}, {"other/net.auto.tfvars.json": "{}"}} {
		w = newPush(t)
		w.files[base] = files
		w.mustDeliver()

		if got := w.files[made][file]; got != "{\n  \"size\": \""+canary+"\"\n}\n" {
			t.Errorf("file = %q", got)
		}
	}
}

// TestDeliverPushNamesTheChangedFile changes a different key on the branch. A
// direct push has no review, so the job stops.
func TestDeliverPushNamesTheChangedFile(t *testing.T) {
	t.Parallel()

	w := newPush(t)
	w.heads[mainRef] = pushed
	w.files[pushed] = map[string]string{file: `{"size": "s", "zone": "b"}`}
	w.mustFail(`the file "` + file + `" changed on the branch`)

	if w.count("Commit") != 0 {
		t.Errorf("calls = %v, want no commit", w.calls)
	}
}

// serverErrors are failures that the executor does not know.
func serverErrors() map[string]func(w *delivery) {
	return map[string]func(w *delivery){
		"store": func(w *delivery) { w.fail["Starter"] = slices.Repeat([]error{errStore}, 40) },
		"panic": func(w *delivery) { w.after["Head"] = func() { panic(canary) } },
	}
}

// TestDeliverErrorsOfTheServer gives such a failure for a short time. It ends no
// job, whatever the number of the claims, and the log names the job.
func TestDeliverErrorsOfTheServer(t *testing.T) {
	t.Parallel()

	for name, set := range serverErrors() {
		w := newDelivery(t)
		set(w)

		logs := &bytes.Buffer{}
		w.logger = slog.New(slog.NewTextHandler(logs, nil))

		for range map[string]int{"store": 20, "panic": 10}[name] {
			if err := w.runOnce(); err == nil || strings.Contains(err.Error(), canary) || w.outcome != nil {
				t.Fatalf("%s: RunOnce = %v, outcome = %+v; want a release", name, err, w.outcome)
			}
		}

		if strings.Contains(logs.String(), canary) || !strings.Contains(logs.String(), jobID) {
			t.Errorf("%s: the log has the value of the panic, or does not name the job", name)
		}
	}
}

// TestDeliverErrorsOfTheServerEnd gives such a failure for a long time. The job
// must not come back for ever.
func TestDeliverErrorsOfTheServerEnd(t *testing.T) {
	t.Parallel()

	for name, set := range serverErrors() {
		w := newDelivery(t)
		set(w)

		w.job.Phases[0].Claims = 9

		// The time helps a store that does not answer, and not a panic.
		if name == "store" {
			w.now = w.now.Add(2 * time.Hour)
		}

		if err := w.runOnce(); err == nil || w.outcome != nil {
			t.Fatalf("RunOnce = %v, outcome = %+v; want a release of claim 10", err, w.outcome)
		}

		w.mustFail(" times")
	}
}

// TestDeliverManyFiles makes each read take a part of the time limit of one
// call. The number of the files must not make the job fail.
func TestDeliverManyFiles(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Edits = nil

	for i := range 10 {
		w.job.Spec.Edits = append(w.job.Spec.Edits, job.FileEdit{
			Path: fmt.Sprintf("f%d.tfvars.json", i), Keys: map[string][]byte{"b": []byte(`1`)},
		})
	}

	// Each read fails 1 time, more often than one step may try.
	reads := 0
	w.after["ReadFile"] = func() {
		reads++
		if reads%2 == 1 {
			w.fail["ReadFile"] = down(1)
		}
	}
	w.mustDeliver()

	if len(w.waits) != 10 {
		t.Errorf("waits = %v, want 10", w.waits)
	}
}

// TestDeliverSecurityEntry checks that the entry names the commit and the check.
func TestDeliverSecurityEntry(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Phases[0].Claims, w.untrust = 1, true
	w.mustFail("was not made by the Git host connection")

	if len(w.entries) != 1 || changeOf(w.entries[0], "commit") != pushed ||
		changeOf(w.entries[0], "check") != "is not verified" {
		t.Errorf("entries = %+v, want the commit and the check", w.entries)
	}

	// An adapter that puts a text in place of the ID adds no text to the log.
	w = newDelivery(t)
	w.job.Phases[0].Claims = 1
	w.fail["FindCommit"] = []error{&forge.UntrustedCommitError{Commit: canary, Check: canary}}
	w.mustFail("was not made by the Git host connection")

	if len(w.entries) != 1 || strings.Contains(fmt.Sprint(w.entries), canary) {
		t.Errorf("entries = %+v, want one with no text of the adapter", w.entries)
	}
}

// changeOf returns the new value of key in e, or an empty string.
func changeOf(e audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// TestDeliverWrongReview gives a review request that the job did not ask for.
func TestDeliverWrongReview(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(r *forge.Review){
		"branch": func(r *forge.Review) { r.Branch = "dustpan/job-2" },
		"target": func(r *forge.Review) { r.Target = "scratch" },
		"fork":   func(r *forge.Review) { r.HeadRepoID = "2" },
	} {
		w := newDelivery(t)
		w.badOpen = change
		w.mustFail("a different review request")

		if w.count("OpenReview") != 1 {
			t.Errorf("%s: calls = %v", name, w.calls)
		}
	}
}

// TestDeliverStoppedServer stops the server in a call. The job must not fail.
func TestDeliverStoppedServer(t *testing.T) {
	t.Parallel()

	for _, method := range []string{"Commit", "Open"} {
		w := newDelivery(t)
		ctx, cancel := context.WithCancel(t.Context())
		w.after[method], w.fail[method] = func() { w.cancel = method == "Commit"; cancel() }, []error{forge.ErrRefused}

		err := w.service().RunOnce(ctx)
		if err == nil || w.released != 1 || w.outcome != nil || w.count("FindCommit") != 0 {
			t.Errorf("%s: RunOnce = %v, released = %d, calls = %v", method, err, w.released, w.calls)
		}
	}
}

// TestDeliverFenced shows that a run of an earlier fence writes nothing.
func TestDeliverFenced(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.recordErr = namespace.ErrFenced

	if err := w.runOnce(); !errors.Is(err, namespace.ErrFenced) || w.released != 0 || w.outcome != nil {
		t.Errorf("RunOnce = %v, released = %d, outcome = %+v", err, w.released, w.outcome)
	}
}

// TestDeliverFailedReviewSearch gives an error for the commit of a merged review
// request. The run must not make a second commit.
func TestDeliverFailedReviewSearch(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.open(jobBranch, mainRef)
	w.reviews[0].State = forge.ReviewMerged
	w.job.Phases[0].Claims, w.fail["FindReviewCommit"] = 1, refusedToken(2)
	w.mustFail("connection is not usable")

	if w.count("Commit") != 0 || w.count("FindCommit") != 0 {
		t.Errorf("calls = %v, want no commit", w.calls)
	}
}

// TestDeliverLongKey checks that a reason with a long key has a limit.
func TestDeliverLongKey(t *testing.T) {
	t.Parallel()

	key := strings.Repeat("k", 900)

	w := newDelivery(t)
	w.job.Spec.Edits[0].Keys = map[string][]byte{key: []byte("1")}
	w.heads[mainRef], w.files[pushed] = pushed, map[string]string{file: `{"` + key + `": 2}`}
	w.mustFail("the key ")

	if n := len(w.outcome.Message); n > 600 {
		t.Errorf("reason has %d bytes", n)
	}
}

func TestDeliverWithoutABranch(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Location.Ref = ""
	w.mustFail("needs a repository and a branch")
}

// TestMessageLimits checks a name and an address that a Git host refuses, and an
// edit whose names together are larger than a message can be.
func TestMessageLimits(t *testing.T) {
	t.Parallel()

	const address = "42+ada@users.noreply.github.com"

	for _, s := range []writebacksvc.Starter{
		{Name: " Ada", Address: address},
		{Name: "Ada ", Address: address},
		{Name: strings.Repeat("龍", 100), Address: address},
		{Name: "Ada", Address: strings.Repeat("a", 250) + "@example.com"},
	} {
		w := newDelivery(t)
		w.starter = s
		w.mustDeliver()

		if got := w.commits[jobBranch].Author; got != (forge.Person{Name: "", Email: ""}) {
			t.Errorf("author = %+v, want none", got)
		}
	}

	w := newDelivery(t)
	w.job.Spec.Edits = nil

	for i := range 10 {
		keys := map[string][]byte{}
		for k := range 20 {
			keys[fmt.Sprintf("k%02d%s", k, strings.Repeat("x", 900))] = []byte("1")
		}

		w.job.Spec.Edits = append(w.job.Spec.Edits, job.FileEdit{Path: fmt.Sprintf("f%d.tfvars.json", i), Keys: keys})
	}

	w.mustDeliver()

	m := w.commits[jobBranch].Message
	if len(m) > 40<<10 || !strings.Contains(m, " other keys\n") || !strings.Contains(m, " other files\n") {
		t.Errorf("message has %d bytes: %s", len(m), m[max(0, len(m)-200):])
	}
}

func TestNewNeedsEachOneDependency(t *testing.T) {
	t.Parallel()

	optional := []string{"PollEvery", "Wait", "Now"}

	for i := range reflect.TypeFor[writebacksvc.Config]().NumField() {
		cfg := newDelivery(t).config()
		field := reflect.ValueOf(&cfg).Elem().Field(i)
		field.SetZero()

		name := reflect.TypeFor[writebacksvc.Config]().Field(i).Name

		if _, err := writebacksvc.New(cfg); errors.Is(err, writebacksvc.ErrConfig) == slices.Contains(optional, name) {
			t.Errorf("New without %s = %v", name, err)
		}
	}
}

// TestDeliverLogsTheCause checks that the log names the class of the error, and
// that a normal cancel gives no warning.
func TestDeliverLogsTheCause(t *testing.T) {
	t.Parallel()

	for want, set := range map[string]func(w *delivery){
		"error=githost_auth": func(w *delivery) { w.fail["Open"] = []error{forge.ErrAuth} },
		"error=error":        func(w *delivery) { w.fail["Starter"] = []error{errStore} },
		"":                   func(w *delivery) { w.cancel = true },
	} {
		w := newPush(t)
		set(w)

		logs := &bytes.Buffer{}
		w.logger = slog.New(slog.NewTextHandler(logs, nil))

		if err := w.runOnce(); (err != nil) != (want == "error=error") {
			t.Errorf("%q: RunOnce = %v", want, err)
		}

		if got := logs.String(); !strings.Contains(got, want) || strings.Contains(got, "WARN") != (want != "") {
			t.Errorf("log = %q, want %q", got, want)
		}
	}
}
