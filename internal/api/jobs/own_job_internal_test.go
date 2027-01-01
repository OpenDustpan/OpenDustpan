package jobs

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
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
	phase.Refusals = []job.Refusal{{
		Runner: "person-l", Reason: job.ReleaseImagePullFailed, At: time.Unix(1, 0), OthersFirstUntil: time.Unix(2, 0),
	}}
	j.Phases = []job.Phase{phase}

	full := toJobResponse(&j, policy, false)
	full.Phases[0].ProxyRecords = new(recordsCompleteness)
	full.VerifiedBy, full.VerificationReason = "person-m", "person-n"

	text := func(doc jobResponse) string {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}

		return string(raw)
	}

	person, own := text(full), text(withoutPersons(&full))

	for _, suffix := range "abcdefghijklmn" {
		if name := "person-" + string(suffix); !strings.Contains(person, name) {
			t.Errorf("the document for a person has no %s: %s", name, person)
		}
	}

	if !strings.Contains(person, `"proxyRecords"`) || strings.Contains(own, `"proxyRecords"`) {
		t.Errorf("proxyRecords must be in the first document only:\n%s\n%s", person, own)
	}

	if strings.Contains(own, "person-") {
		t.Errorf("the document for the job names a person: %s", own)
	}

	for _, want := range []string{
		`"refusals":[]`, `"job-1"`, `"trg-1"`, `"frz-1"`, `"approvals":2`, `"another-principal"`,
	} {
		if !strings.Contains(own, want) {
			t.Errorf("the document for the job has no %s: %s", want, own)
		}
	}
}

// A job can tell how an approval was made without learning who may
// approve it or who did. The full answer still names both.
func TestOwnJobKeepsTheMachineMarkWithoutThePrincipal(t *testing.T) {
	t.Parallel()

	var (
		j      job.Job
		phase  job.Phase
		g      job.Gate
		a      job.Approval
		policy gate.ApproverPolicy
	)

	g.MachineIDs, g.HumansOnly = []string{"prn-bot"}, true
	a.Subject, a.Credential = "build-bot", identity.CredentialAccessToken
	phase.Gates, phase.Approvals = []job.Gate{g}, []job.Approval{a}
	j.Phases = []job.Phase{phase}

	full := toJobResponse(&j, policy, false)
	own := withoutPersons(&full)
	visible := full.Phases[0]
	if !slices.Equal(visible.Gates[0].MachineIDs, g.MachineIDs) || visible.Approvals[0].Subject != a.Subject ||
		!visible.Approvals[0].Machine {
		t.Fatal("the full response lost the machine approval")
	}

	redacted := own.Phases[0]
	if !visible.Gates[0].HumansOnly || !redacted.Gates[0].HumansOnly {
		t.Fatal("the humans-only rule is missing")
	}
	if visible.Gates[0].MachineEligibility == nil || redacted.Gates[0].MachineEligibility != nil {
		t.Fatal("only the full response may show which machines can approve")
	}
	if redacted.Gates[0].MachineIDs != nil || redacted.Approvals[0].Subject != "another-principal" ||
		!redacted.Approvals[0].Machine {
		t.Fatal("the job needs the machine mark without the principal names or IDs")
	}
}

// fillText puts text in each string below v, and makes each pointer and one element
// of each list, so that every field of a document has a value. A value of another kind
// holds no text and no other value.
func fillText(v reflect.Value, text string) {
	fill := map[reflect.Kind]func(){
		reflect.String: func() { v.SetString(text) },
		reflect.Pointer: func() {
			v.Set(reflect.New(v.Type().Elem()))
			fillText(v.Elem(), text)
		},
		reflect.Slice: func() {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			fillText(v.Index(0), text)
		},
		reflect.Map: func() {
			key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
			fillText(key, "key")
			fillText(value, text)
			v.Set(reflect.MakeMap(v.Type()))
			v.SetMapIndex(key, value)
		},
		reflect.Struct: func() {
			for _, field := range v.Fields() {
				if field.CanSet() {
					fillText(field, text)
				}
			}
		},
	}

	if f, ok := fill[v.Kind()]; ok {
		f()
	}
}

// textPaths returns the JSON path of each string of doc that is text.
func textPaths(doc any, path, text string) []string {
	var out []string

	switch d := doc.(type) {
	case string:
		if d == text {
			return []string{path}
		}
	case []any:
		for _, item := range d {
			out = append(out, textPaths(item, path+"[]", text)...)
		}
	case map[string]any:
		for key, item := range d {
			out = append(out, textPaths(item, path+"."+key, text)...)
		}
	default:
	}

	return out
}

// TestDocumentForTheOwnJobKeepsTheseFields fills every string of the document, also
// in the nested types. A new field of a nested type fails this test until a change
// decides if a job token can read it.
func TestDocumentForTheOwnJobKeepsTheseFields(t *testing.T) {
	t.Parallel()

	const text = "marked"

	var full jobResponse

	fillText(reflect.ValueOf(&full).Elem(), text)

	raw, err := json.Marshal(withoutPersons(&full))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	var doc any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}

	got := textPaths(doc, "", text)
	slices.Sort(got)

	if want := ownJobFields(); !slices.Equal(got, want) {
		t.Errorf("fields with text =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// ownJobFields are the fields with text that a job token can read of its own job. No
// field of this list holds a login, a group or the comment of a person.
func ownJobFields() []string {
	return []string{
		".breakGlass.freeze",
		".changeHold.reason",
		".closed.commit",
		".closed.versionID",
		".defaulted[]",
		".delivery.branch",
		".delivery.commit",
		".delivery.delivery",
		".delivery.reviewRequest",
		".executor",
		".id",
		".labelWait.reason",
		".labelWait.state",
		".location.connection",
		".location.directory",
		".location.ref",
		".location.repository",
		".location.revision",
		".location.revisionSource",
		".location.source",
		".missingLabels.key",
		".namespace",
		".operation",
		".outcome",
		".outcomeCode",
		".phases[].approvals[].for[]",
		".phases[].approvals[].gate",
		".phases[].approvals[].verdict",
		".phases[].executor",
		".phases[].gates[].name",
		".phases[].gates[].type",
		".phases[].kind",
		".phases[].plan.id",
		".phases[].plan.parts[].kind",
		".phases[].plan.parts[].sha256",
		".phases[].plan.stateVersion",
		".phases[].stateVersion",
		".phases[].steps[].cleanupMode",
		".phases[].steps[].log.id",
		".phases[].steps[].name",
		".pool",
		".poolID",
		".profiles[].attachment",
		".profiles[].id",
		".profiles[].imports[].id",
		".profiles[].imports[].name",
		".profiles[].name",
		".purpose",
		".requiredLabels.key",
		".source",
		".state",
		".steps[].name",
		".steps[].phase",
		".steps[].role",
		".tokenLimit.actions[]",
		".tokenLimit.startupReads[]",
		".trigger.id",
		".unit.id",
		".unit.name",
		".unit.tool",
		".verification",
		".wait",
		".waitsFor",
	}
}

// TestJobMachineEligibility checks the restrictions that a job adds to
// its rule. A stored window excludes machines even when fresh steps are off.
func TestJobMachineEligibility(t *testing.T) {
	t.Parallel()

	var (
		j      job.Job
		phase  job.Phase
		g      job.Gate
		policy gate.ApproverPolicy
	)

	j.StartedByID = "prn-a"
	g.Approvals = 2
	g.MachineIDs = []string{"prn-a", "prn-b", "prn-c"}
	phase.Gates = []job.Gate{g}
	j.Phases = []job.Phase{phase}
	read := func(fresh bool) gateResponse {
		return toJobResponse(&j, policy, fresh).Phases[0].Gates[0]
	}
	eligible := read(false).MachineEligibility
	if eligible == nil || !eligible.MachinesAlone || len(eligible.Entries) != 3 ||
		eligible.Entries[0].Eligible || eligible.Entries[0].Reason != "starter" {
		t.Fatalf("want two machines besides the starter, got %+v", eligible)
	}

	j.Spec.Operation = job.OperationDestroy
	destroy := read(true).MachineEligibility
	if destroy.MachinesAlone || destroy.Entries[1].Eligible || destroy.Entries[1].Reason != "destroy-step" {
		t.Fatalf("destroy with a fresh step admits a machine: %+v", destroy)
	}

	j.Phases[0].Gates[0].FreshAuth.Set = true
	window := read(false).MachineEligibility
	if window.MachinesAlone || window.Entries[1].Eligible || window.Entries[1].Reason != "fresh-window" {
		t.Fatalf("stored window admits a machine: %+v", window)
	}
}
