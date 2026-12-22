package jobs

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestDocumentForTheOwnJobNamesNoPerson fills each field of a job that can hold a
// login, a group or the text of a person. A person sees all of them. The job token
// of the job sees none, and it still sees the counts of the gate.
func TestDocumentForTheOwnJobNamesNoPerson(t *testing.T) {
	t.Parallel()

	var j job.Job

	j.ID, j.State, j.Reason = "job-1", job.StateRunning, "rejected by person-a"
	j.StartedBy, j.Agent, j.AgentMode = "person-b", "person-c", "person-d"
	j.Trigger = &job.TriggerRef{ID: "trg-1", Saver: "person-e"}
	j.BreakGlass = &job.BreakGlass{Reason: "person-f", Freeze: "frz-1"}

	var phase job.Phase

	phase.Kind = job.PhasePlan
	var (
		g        job.Gate
		approval job.Approval
		policy   gate.ApproverPolicy
	)

	g.Name, g.Approvals, g.Groups, g.Users = "default", 2, []string{"person-g"}, []string{"person-h"}
	approval.Subject, approval.Agent, approval.Comment = "person-i", "person-j", "person-k"
	approval.Verdict, approval.At = job.VerdictApprove, time.Unix(1, 0)
	phase.Gates, phase.Approvals = []job.Gate{g}, []job.Approval{approval}
	j.Phases = []job.Phase{phase}

	full := toJobResponse(&j, policy, false)

	text := func(doc jobResponse) string {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}

		return string(raw)
	}

	person, own := text(full), text(withoutPersons(&full))

	for _, suffix := range "abcdefghijk" {
		if name := "person-" + string(suffix); !strings.Contains(person, name) {
			t.Errorf("the document for a person has no %s: %s", name, person)
		}
	}

	if strings.Contains(own, "person-") {
		t.Errorf("the document for the job names a person: %s", own)
	}

	for _, want := range []string{`"job-1"`, `"trg-1"`, `"frz-1"`, `"approvals":2`, `"another-principal"`} {
		if !strings.Contains(own, want) {
			t.Errorf("the document for the job has no %s: %s", want, own)
		}
	}
}
