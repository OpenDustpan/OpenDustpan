//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/e2e/githubfake"
)

// The states of a write-back job that the steps wait for.
const (
	writeBackWaits    = "awaiting-state"
	writeBackDone     = "succeeded"
	writeBackRejected = "rejected"
	writeBackFailed   = "failed"
)

// writeBackJob is the part of a job answer that the steps read.
type writeBackJob struct {
	ID       string            `json:"id"`
	State    string            `json:"state"`
	Reason   string            `json:"reason"`
	Delivery writeBackDelivery `json:"delivery"`
	// The verification, with the rule that answered or the reason.
	Verification       string `json:"verification"`
	VerifiedBy         string `json:"verifiedBy"`
	VerificationReason string `json:"verificationReason"`
}

type writeBackDelivery struct {
	Commit        string `json:"commit"`
	Branch        string `json:"branch"`
	ReviewRequest string `json:"reviewRequest"`
	MergedAt      string `json:"mergedAt"`
}

type writeBackUnit struct {
	UnitID string `json:"unitID"`
}

type writeBackUnitList struct {
	Units []writeBackUnit `json:"units"`
}

// operatorConnects registers the app, gives the installation to the namespace, and makes
// the connection and the runner pool.
func (s *writeBackScenario) operatorConnects(t *testing.T) {
	t.Helper()

	key, err := json.Marshal(s.host.fake.PrivateKeyPEM())
	if err != nil {
		t.Fatalf("encode the key: %v", err)
	}

	var reg webhookRegistration

	created := s.host.do(t, http.MethodPut, s.host.app, `{"appID":"`+e2e.GitHostAppID+`","apiAddress":"`+
		s.host.fake.URL()+`","privateKey":`+string(key)+`,"eventSecret":"`+e2eEventSecret+`"}`, http.StatusCreated)
	if err = json.Unmarshal([]byte(created), &reg); err != nil {
		t.Fatalf("decode the registration: %v", err)
	}

	s.hookID = reg.HookID
	s.host.do(t, http.MethodPut, s.host.assign, `{"namespace":"`+e2e.Namespace+`"}`, http.StatusCreated)

	var conn e2eHostConnection

	created = s.host.do(t, http.MethodPost, s.host.conns, `{"kind":"github","auth":"app","installationID":"`+
		e2e.GitHostInstallationID+`","push":true}`, http.StatusCreated)
	if err = json.Unmarshal([]byte(created), &conn); err != nil {
		t.Fatalf("decode the connection: %v", err)
	}

	s.conn = conn.ID

	s.post(t, "create the runner pool",
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/runner-pools",
		`{"name":"ci","purpose":"jobs","lease":30000,"isolation":["process"]}`, &struct{}{})

	var list writeBackUnitList

	s.send(t, e2e.APIStepSpec{
		UserAgent: writeBackAgent, Name: "write-back: list the units", Method: http.MethodGet, Path: writeBackUnits,
		Body: "", Want: http.StatusOK, Scheme: "token", Check: nil,
	}, &list)

	if len(list.Units) != 1 {
		t.Fatalf("units = %+v, want one", list.Units)
	}

	s.unitID = list.Units[0].UnitID
}

// settings stores the code location and the delivery of the unit. version is the version
// of the stored settings.
func (s *writeBackScenario) settings(t *testing.T, version int, delivery string) {
	t.Helper()

	writeBack := ""
	if delivery != "" {
		writeBack = `,"writeBack":{"delivery":"` + delivery + `"}`
	}

	s.host.env.APIStepWithHeaders(t.Context(), t, e2e.APIStepSpec{
		UserAgent: writeBackAgent, Name: "write-back: settings " + strconv.Itoa(version), Method: http.MethodPut,
		Path: writeBackUnits + "/" + s.unitID + "/settings",
		Body: `{"codeLocation":{"connection":"` + s.conn + `","repository":"` + writeBackRepo +
			`","ref":"main","directory":"` + path.Clean(writeBackDir) + `"}` + writeBack + `}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	}, map[string]string{"If-Match": strconv.Quote(strconv.Itoa(version))})
}

// edit starts a job that sets the key to value.
func (s *writeBackScenario) edit(t *testing.T, value string) string {
	t.Helper()

	if wait := s.nextEdit.Sub(s.host.fake.Events().CurrentTime()); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-t.Context().Done():
			t.Fatal("the test ended before the next edit")
		}
	}

	var job writeBackJob

	answer := s.post(t, "edit to "+value, jobsRoute,
		`{"unit":{"tool":"`+s.apiName+`","name":"`+s.unit+`"},"operation":"apply","edits":[{"path":"`+s.file+
			`","keys":{"`+s.key+`":"`+value+`"}}],"reason":"e2e"}`, &job)

	if job.ID == "" || strings.Contains(answer, value) {
		t.Fatalf("answer of the start = %s, want an ID and no value", answer)
	}

	return job.ID
}

// waitFor reads the job until it is in state and done accepts it.
func (s *writeBackScenario) waitFor(t *testing.T, id, state string, done func(j *writeBackJob) bool) writeBackJob {
	t.Helper()

	tick := time.NewTicker(writeBackTick)
	defer tick.Stop()

	limit := time.NewTimer(writeBackLimit)
	defer limit.Stop()

	for {
		status, body, err := s.host.env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("read the job = %d, %v: %s", status, err, body)
		}

		var job writeBackJob
		if err = json.Unmarshal([]byte(body), &job); err != nil {
			t.Fatalf("decode the job: %v", err)
		}

		if job.State == state && done(&job) {
			return job
		}

		if job.State != state && realRunEnded(job.State) {
			t.Fatalf("the job ended %s (%s), want %s", job.State, job.Reason, state)
		}

		select {
		case <-tick.C:
		case <-limit.C:
			t.Fatalf("the job is %s after %v, want %s: %s", job.State, writeBackLimit, state, body)
		}
	}
}

// verified waits for the verification of the job. The Pulumi CLI reports the commit of its
// checkout, so the rule answers. The OpenTofu CLI reports none.
func (s *writeBackScenario) verified(t *testing.T, id, rule string) {
	t.Helper()

	job := s.waitFor(t, id, writeBackDone, func(j *writeBackJob) bool { return j.Verification != "pending" })

	want := writeBackJob{
		ID: "", State: "", Reason: "", Delivery: job.Delivery,
		Verification: "unverified", VerifiedBy: "", VerificationReason: "the state version names no commit",
	}
	if s.reportsCommit {
		want.Verification, want.VerifiedBy, want.VerificationReason = "verified", rule, ""
	}

	if job.Verification != want.Verification || job.VerifiedBy != want.VerifiedBy ||
		job.VerificationReason != want.VerificationReason {
		t.Fatalf("verification = %q by %q (%s), want %q by %q (%s)", job.Verification, job.VerifiedBy,
			job.VerificationReason, want.Verification, want.VerifiedBy, want.VerificationReason)
	}
}

func anyJob(*writeBackJob) bool      { return true }
func mergedJob(j *writeBackJob) bool { return j.Delivery.MergedAt != "" }

// checkCommit proves that the head of ref is the commit of the job, with its trailer.
func (s *writeBackScenario) checkCommit(t *testing.T, ref string, job *writeBackJob) githubfake.Commit {
	t.Helper()

	head, err := s.host.fake.Events().Head(writeBackRepo, ref)
	if err != nil {
		t.Fatalf("read the head of %s: %v", ref, err)
	}

	if head.ID != job.Delivery.Commit ||
		!slices.Contains(strings.Split(head.Message, "\n"), "Dustpan-Job: "+job.ID) {
		t.Fatalf("head of %s = %+v, want the commit %s with the trailer of the job %s", ref, head,
			job.Delivery.Commit, job.ID)
	}

	return head
}

// pullEvent sends the event of the end of the pull request.
func (s *writeBackScenario) pullEvent(t *testing.T, number int, merged bool) {
	t.Helper()

	var pr githubfake.PullRequest

	pr.Number, pr.Merged, pr.BaseBranch = number, merged, "main"

	fake := s.host.fake.Events()
	delivery := fake.NewDelivery(githubfake.Hook{ID: 1, Secret: []byte(e2eEventSecret)},
		fake.PullRequestEvent(githubfake.ReviewClosed, writeBackRepo, pr, githubfake.Sender{ID: 7, Login: "octo"}))

	if sent := s.host.env.DeliverWebhook(t.Context(), t, s.host.fake, "/webhooks/"+s.hookID, delivery); sent.Status !=
		http.StatusNoContent {
		t.Fatalf("the event answers %d, want 204", sent.Status)
	}
}

// readAfterDelivery waits until the server did its one read of the pull request after the
// delivery. Without this, that read could find the end that the event reports.
func (s *writeBackScenario) readAfterDelivery(t *testing.T, id string, number int) {
	t.Helper()

	tick := time.NewTicker(writeBackTick)
	defer tick.Stop()

	limit := time.NewTimer(writeBackLimit)
	defer limit.Stop()

	for !s.didRead(id, number) {
		select {
		case <-tick.C:
		case <-limit.C:
			t.Fatalf("the server did not read the pull request of %s in %v", id, writeBackLimit)
		}
	}
}

// didRead checks for both calls of FindReview. The list gives the number, but
// the next GET gives the state. If the test closes the pull request between
// the calls, the server can learn the end before it gets the event.
func (s *writeBackScenario) didRead(id string, number int) bool {
	const pulls = "/repos/" + writeBackRepo + "/pulls"

	detail := pulls + "/" + strconv.Itoa(number)
	opened, listed := false, false

	for _, r := range s.host.fake.Events().Requests() {
		if r.Method == http.MethodPost && r.URI == pulls && strings.Contains(string(r.Body), id) {
			opened = true
		}

		if !opened || r.Method != http.MethodGet || r.Status != http.StatusOK {
			continue
		}

		if listed && r.URI == detail {
			return true
		}

		if strings.HasPrefix(r.URI, pulls+"?") && strings.Contains(r.URI, id) {
			listed = true
		}
	}

	return false
}

// stillOpen proves that the job does not know the end of its pull request.
func (s *writeBackScenario) stillOpen(t *testing.T, id string) {
	t.Helper()

	s.waitFor(t, id, writeBackWaits, func(j *writeBackJob) bool {
		if mergedJob(j) {
			t.Fatal("the job knows the merge before the event")
		}

		return true
	})
}

// opened waits for the pull request of the job and returns its number.
func (s *writeBackScenario) opened(t *testing.T, id string) int {
	t.Helper()

	job := s.waitFor(t, id, writeBackWaits, anyJob)
	s.checkCommit(t, "dustpan/"+id, &job)

	number, err := strconv.Atoi(path.Base(job.Delivery.ReviewRequest))
	if err != nil {
		t.Fatalf("review request = %q, want an address with a number", job.Delivery.ReviewRequest)
	}

	s.readAfterDelivery(t, id, number)

	return number
}

// editThroughReview edits a value with the default delivery. main does not change
// before a person merges. The apply of the merged value ends the job.
func (s *writeBackScenario) editThroughReview(t *testing.T) {
	t.Helper()

	before, err := s.host.fake.Events().Head(writeBackRepo, "main")
	if err != nil {
		t.Fatalf("read main: %v", err)
	}

	files := s.files(t, "main")
	id := s.edit(t, "large")
	number := s.opened(t, id)
	edited, err := s.host.fake.Events().Head(writeBackRepo, "dustpan/"+id)
	if err != nil || edited.Parent != before.ID {
		t.Fatalf("the parent of the commit = %s, %v; want %s: one commit for the job", edited.Parent, err, before.ID)
	}

	s.onlyTheValueChanges(t, "dustpan/"+id, files, "small", "large")

	if head, headErr := s.host.fake.Events().Head(writeBackRepo, "main"); headErr != nil || head.ID != before.ID {
		t.Fatalf("main = %s, %v; want no commit before the merge", head.ID, headErr)
	}

	s.planHides(t, "large")

	if err = s.host.fake.Events().MergePull(writeBackRepo, number); err != nil {
		t.Fatalf("merge the pull request: %v", err)
	}

	s.stillOpen(t, id)
	s.pullEvent(t, number, true)
	s.waitFor(t, id, writeBackWaits, mergedJob)

	s.planShows(t, "large")
	s.deploys(t)
	// The fake keeps only the first parent of a merge, as a squash does.
	s.verified(t, id, "merge-commit")
}

// closeRejects closes the pull request with no merge.
func (s *writeBackScenario) closeRejects(t *testing.T) {
	t.Helper()

	id := s.edit(t, "refused-by-a-person")
	number := s.opened(t, id)

	if err := s.host.fake.Events().ClosePull(writeBackRepo, number); err != nil {
		t.Fatalf("close the pull request: %v", err)
	}

	s.stillOpen(t, id)
	s.pullEvent(t, number, false)
	s.waitFor(t, id, writeBackRejected, anyJob)
}

// editDirectly edits a value with the delivery direct-push. GitHub answers 503 to the
// first push and makes no commit. The server pushes again, and that push makes the one
// commit of the job. The server limits the edits in a minute, so one edit proves both.
func (s *writeBackScenario) editDirectly(t *testing.T) {
	t.Helper()

	before, err := s.host.fake.Events().Head(writeBackRepo, "main")
	if err != nil {
		t.Fatalf("read main: %v", err)
	}

	files, seen := s.files(t, "main"), s.host.fake.Events().Calls()

	s.host.fake.Events().BusyCommits(1)

	id := s.edit(t, "huge")
	job := s.waitFor(t, id, writeBackWaits, anyJob)

	if job.Delivery.ReviewRequest != "" {
		t.Fatalf("delivery = %+v, want no review request", job.Delivery)
	}

	pushes := s.pushAnswers(seen)
	if !slices.Equal(pushes, []int{http.StatusServiceUnavailable, http.StatusOK}) {
		t.Fatalf("the pushes got the answers %v, want a 503 and then a success", pushes)
	}

	if head := s.checkCommit(t, "main", &job); head.Parent != before.ID {
		t.Fatalf("the parent of the commit = %s, want %s: one commit for the job", head.Parent, before.ID)
	}

	s.onlyTheValueChanges(t, "main", files, "large", "huge")
	s.planShows(t, "huge")
	s.deploys(t)
	s.verified(t, id, "delivered-commit")
}

// lostAnswerMakesOneCommit makes GitHub take the push and lose its answer. The server
// finds the commit and makes no second one.
func (s *writeBackScenario) lostAnswerMakesOneCommit(t *testing.T) {
	t.Helper()

	before, err := s.host.fake.Events().Head(writeBackRepo, "main")
	if err != nil {
		t.Fatalf("read main: %v", err)
	}

	seen := s.host.fake.Events().Calls()

	s.host.fake.Events().LoseAnswers(1)

	id := s.edit(t, "medium")
	job := s.waitFor(t, id, writeBackWaits, anyJob)

	pushes := s.pushAnswers(seen)
	if !slices.Equal(pushes, []int{http.StatusServiceUnavailable}) {
		t.Fatalf("the pushes got the answers %v, want one push with a lost answer", pushes)
	}

	if head := s.checkCommit(t, "main", &job); head.Parent != before.ID {
		t.Fatalf("the parent of the commit = %s, want %s: one commit for the job", head.Parent, before.ID)
	}

	s.planShows(t, "medium")
	s.deploys(t)
	s.verified(t, id, "delivered-commit")
}

// pushAnswers returns the status of each push after the first seen requests. The delete of
// a branch is no push.
func (s *writeBackScenario) pushAnswers(seen int) []int {
	var pushes []int

	for _, r := range s.host.fake.Events().Requests()[seen:] {
		if r.URI == "/graphql" && githubfake.IsCommitCall(r.Body) {
			pushes = append(pushes, r.Status)
		}
	}

	return pushes
}

// files returns the files of the repository at ref.
func (s *writeBackScenario) files(t *testing.T, ref string) map[string][]byte {
	t.Helper()

	files, err := s.host.fake.Events().Files(writeBackRepo, ref)
	if err != nil {
		t.Fatalf("read the files of %s: %v", ref, err)
	}

	return files
}

// onlyTheValueChanges proves that ref has the files of before, with the value to in
// place of from in the config file and no other change.
func (s *writeBackScenario) onlyTheValueChanges(
	t *testing.T, ref string, before map[string][]byte, from, to string,
) {
	t.Helper()

	want, config := maps.Clone(before), writeBackDir+s.file
	want[config] = bytes.Replace(before[config], []byte(from), []byte(to), 1)

	if got := s.files(t, ref); !maps.EqualFunc(got, want, bytes.Equal) || bytes.Equal(want[config], before[config]) {
		t.Fatalf("files of %s = %q, want %q", ref, got, want)
	}
}

// planHides checks out main and proves that the plan of the CLI does not have the value.
func (s *writeBackScenario) planHides(t *testing.T, value string) {
	t.Helper()

	s.checkout(t, "main")
	s.host.env.Step(t.Context(), t, step("write-back: the plan does not show "+value, func(r e2e.Result) error {
		if strings.Contains(r.Stdout, value) {
			return fmt.Errorf("%w: the plan shows %q before the merge:\n%s", errJobDoc, value, r.Stdout)
		}

		return nil
	}, s.plan...))
}

// refusalFailsTheJob protects the branch, so GitHub refuses the push.
func (s *writeBackScenario) refusalFailsTheJob(t *testing.T) {
	t.Helper()

	fake := s.host.fake.Events()

	before, err := fake.Head(writeBackRepo, "main")
	if err != nil {
		t.Fatalf("read main: %v", err)
	}

	if err = fake.Protect(writeBackRepo, "main"); err != nil {
		t.Fatalf("protect main: %v", err)
	}

	job := s.waitFor(t, s.edit(t, "never"), writeBackFailed, anyJob)
	if !strings.Contains(job.Reason, "refused the write") {
		t.Errorf("reason = %q, want the refusal of the Git host", job.Reason)
	}

	if head, headErr := fake.Head(writeBackRepo, "main"); headErr != nil || head.ID != before.ID {
		t.Fatalf("main = %s, %v; want no commit", head.ID, headErr)
	}
}
