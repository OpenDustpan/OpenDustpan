package jobstore_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// fullJob returns a job with every field of the body set to a value that is
// not the zero value of its type, so that a field that the body forgets
// shows in the comparison.
func fullJob(t *testing.T) job.Job {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	unit = unit.WithUnitID("unt-1")
	at := time.Date(2026, 10, 20, 9, 30, 15, 123456789, time.UTC)
	binding := job.PlanBinding{Plan: "pln-1", DisplaySHA256: "aa", ApplySHA256: "bb", StateVersion: "sv-1"}

	return job.Job{
		ID:          "job-1",
		NamespaceID: "",
		Spec: job.Spec{
			Unit: unit, Operation: job.OperationApply, Purpose: "", Executor: job.ExecutorWriteBack,
			Location: job.Location{
				Connection: "gh", Repository: "acme/infra", Ref: "main", Directory: "net", Revision: "abc",
			},
			LocationSource: job.LocationSourceUnit,
			Steps: []job.Step{{
				Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"},
				Env: map[string]string{"A": "b"}, Dir: "sub", Timeout: time.Minute, AllowFailure: true,
				ChangesResources: true, Outputs: []job.Output{
					job.FileOutput(job.OutputPlanDisplay, "plan.json"),
					job.ProgramOutput([]string{"tofu", "show", "-json", "tfplan"}),
				},
			}},
			Pool: "pool-1", Profiles: testPins(t), Defaulted: []string{"pool", "location"},
			Edits:        []job.FileEdit{{Path: "a.json", Keys: map[string][]byte{"k": []byte(`"v"`)}}},
			Delivery:     job.DeliveryReviewRequest,
			RefProtected: false,
		},
		State: job.StateAwaitingState,
		Wait:  job.WaitFrozen, WaitsFor: "",
		Reason: "because",
		Phases: []job.Phase{{
			Kind: job.PhasePlan, Operation: "dop-1", Claims: 2, Executor: "runner-1",
			Steps: []job.StepRecord{{
				Name: "plan", Token: 3, ExitCode: 2, StartedAt: at, FinishedAt: at.Add(time.Second),
				Log: &job.LogRef{
					ID: "jlv-1", ItemKey: "ik-1", Version: 2, Chunks: 3, SHA256: "cc", Size: 99, CreatedAt: at,
					ClosedAt: at, ExpiresAt: at, RedactedAt: at, ReplacedBy: "bo", Matches: 4,
					Replaces: "jlv-0",
				},
				Earlier: []job.LogRef{{
					ID: "jlv-0", ItemKey: "ik-0", Version: 1, Chunks: 1, SHA256: "aa", Size: 9, CreatedAt: at,
					ClosedAt: at.Add(time.Second), ExpiresAt: at, RedactedAt: at, ReplacedBy: "bo", Matches: 1,
					Replaces: "",
				}},
				CleanupMode: "",
				RunAs:       nil,
			}},
			ProxyLogs: []job.ProxyLog{
				{
					Token:       3,
					Owner:       "@runner",
					Session:     "rps-1",
					RulesDigest: strings.Repeat("ee", 32),
					OpenedAt:    at,
					EndedAt:     at.Add(time.Minute),
					EndedPhase:  true,
					Counts:      proxyrecord.RecordCounts{Allowed: 7, Refused: 8},
					Log: &job.LogRef{
						ID: "jlv-9", ItemKey: "ik-9", Version: 1, Chunks: 2, SHA256: "", Size: 70, CreatedAt: at,
						ClosedAt: at, ExpiresAt: at, RedactedAt: at, ReplacedBy: "", Matches: 0, Replaces: "",
					},
					Mark: nil,
				},
			},
			StateVersion: "sv-1",
			Plan: &job.PlanRef{
				ID:           "pln-1",
				ItemKey:      "ik-2",
				StateVersion: "sv-1",
				Parts: []job.PlanPart{
					{
						Kind: job.OutputPlanApply, Size: 5, SHA256: "dd", Secret: true, StoredSize: 7,
						StoredMD5: "00112233445566778899aabbccddeeff",
					},
				},
				CreatedAt:  at,
				ExpiresAt:  at,
				RedactedAt: at,
			},
			Gates: []job.Gate{
				{
					Type: job.GateApproval, Name: "default/namespace/acme",
					Approvals: 2,
					Groups:    []string{"ops"},
					GroupIDs:  []string{"grp-ops"},
					AllowSelf: true,
					Timeout:   time.Hour,
					BindPlan:  true,
					FreshAuth: gate.FreshAuth{Set: true, Seconds: 300},
					Users:     []string{"bo", "cy"},
					UserIDs:   []string{"prn-bo", "prn-cy"}, MachineIDs: nil, HumansOnly: true,
					UnitOwners: true, Scope: gate.NamespaceScope("acme"),
				},
			},
			Approvals: []job.Approval{
				{
					Gate:    job.GateApproval,
					For:     []string{"default", "default/namespace/acme"},
					Subject: "bo",
					Agent:   "dusty",
					Verdict: job.VerdictReject,
					Comment: "no",
					Plan:    &binding,
					At:      at,
					Auth:    job.ConfirmAuthMFA,
					AuthAt:  at, Credential: identity.CredentialSession, MachineID: "",
				},
			},
			StartedAt: at, FinishedAt: at,
			Refusals: []job.Refusal{
				{Runner: "run-1", Reason: job.ReleaseImagePullFailed, At: at, OthersFirstUntil: at},
			},
			Waits:     1,
			HeldToken: 0,
			Decision: &job.PlanDecision{
				Record: "gdr-1", Result: gate.ResultWarn, Plan: binding, At: at,
				Start: &job.PlanStart{Decision: "gdr-1", Subject: "ada", PrincipalID: "prn-1", At: at},
			},
			Earlier: []job.PhaseAttempt{{
				Claims: 2, Steps: 1, Executor: "rnr-1", StateVersion: "sv-0", Plan: "pln-0", Reason: "stale",
				StartedAt: at, FinishedAt: at, ReplacedAt: at,
			}},
			ReportedAt: time.Time{},
		}},
		Current:    1,
		StartedBy:  "ada",
		Source:     job.SourceSchedule,
		Agent:      "dusty",
		AgentMode:  job.AgentModeDirect,
		BreakGlass: &job.BreakGlass{Reason: "outage", Freeze: "frz-1"},
		Trigger:    &job.TriggerRef{ID: "trg-1", Saver: "user:ada"},
		Delivery: &job.DeliveryResult{
			Delivery: job.DeliveryReviewRequest, Commit: "c0ffee", Branch: "b", ReviewRequest: "https://x/1",
			MergedAt: at, DeliveredAt: at,
		},
		Intent:  &job.DeliveryIntent{Branch: "dustpan/job-1", Changes: "sha256:aa"},
		NoPush:  nil,
		Cleanup: &job.Cleanup{State: job.CleanupKept, Reason: "a person pushed", At: at},
		Closed: &job.StateVersion{
			Unit: unit, VersionID: "sv-2", Commit: "c0ffee", Job: "job-1", At: at, Final: true,
		},
		Verification:     job.VerificationPending,
		VerificationNote: nil,
		IdempotencyKey:   "key",
		RequestHash:      "hash",
		Version:          7,
		CreatedAt:        at,
		UpdatedAt:        at,
		StateChangedAt:   time.Time{},
		StartedByID:      "prn-alice",
		StartedWith:      identity.CredentialSession,
		Restored:         nil,
	}
}

func TestBodyRunInputs(t *testing.T) {
	t.Parallel()

	j := fullJob(t)
	j.Spec.Executor = job.ExecutorRunner
	j.Spec.Operation = job.OperationPlan
	j.Spec.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
	j.Spec.LocationSource = ""
	files := &job.FileSet{
		Digest: "sha256:" + strings.Repeat("a", 64), ManifestSize: 60, TarSize: 1024,
		Limits: job.FileSetLimits{Manifest: 100, Tar: 2048, Content: 800, File: 500, Entries: 5},
	}
	names := []string{"region"}
	spec, err := j.Spec.WithRunInputs(files, names)
	if err != nil {
		t.Fatal(err)
	}
	j.Spec = spec
	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{
		`"fileSet":{"digest":`, `"manifestSize":60`, `"tarSize":1024`,
		`"limits":{"manifest":100`, `"variables":["region"]`,
	} {
		if !strings.Contains(body, field) {
			t.Errorf("missing stored field %s", field)
		}
	}
	var got job.Job
	if err := jobstore.DecodeJobBody(body, &got); err != nil {
		t.Fatal(err)
	}
	stored, variables := got.Spec.RunInputs()
	if !reflect.DeepEqual(stored, files) || !reflect.DeepEqual(variables, names) {
		t.Fatal("the stored inputs changed")
	}

	damaged := strings.Replace(body, `"repository":""`, `"repository":"untrusted"`, 1)
	if err := jobstore.DecodeJobBody(damaged, &got); !errors.Is(err, jobstore.ErrDamaged) {
		t.Fatalf("file set and location = %v, want damaged", err)
	}
}

// TestBodyRoundTrip proves that the body keeps every field that no column
// holds: a job that is encoded and decoded is the job.
func TestBodyRoundTrip(t *testing.T) {
	t.Parallel()

	want := fullJob(t)

	body, err := jobstore.EncodeJobBody(&want)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	// The columns hold these fields, so the body does not.
	var got job.Job

	got.ID, got.State, got.Wait, got.Current, got.IdempotencyKey = want.ID, want.State, want.Wait, want.Current,
		want.IdempotencyKey
	got.Version, got.CreatedAt, got.UpdatedAt = want.Version, want.CreatedAt, want.UpdatedAt

	if err := jobstore.DecodeJobBody(body, &got); err != nil {
		t.Fatalf("DecodeBody = %v", err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded job differs from the job:\n got %+v\nwant %+v", got, want)
	}
}

// TestJobBodyBeforeHumansOnly checks the stored form that predates the flag.
func TestJobBodyBeforeHumansOnly(t *testing.T) {
	t.Parallel()

	body := damagedBody(t, `"humansOnly":true,`, "")
	var got job.Job

	if err := jobstore.DecodeJobBody(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Phases[0].Gates[0].HumansOnly {
		t.Fatal("an old gate acquired a humans-only rule")
	}
}

// profileExecution returns evidence whose values all come from a profile.
func profileExecution(t *testing.T) job.Execution {
	t.Helper()

	o := job.ProfileOrigin("prf-1", 3, "sha256:"+strings.Repeat("ab", 32))

	e, err := job.NewExecution(o, map[job.PhaseKind]time.Duration{job.PhasePlan: time.Hour}, o)
	if err != nil {
		t.Fatal(err)
	}

	return e
}

// TestBodyKeepsTheExecution checks that a stored job keeps the evidence of its execution
// settings, and that a body with no evidence reads as the defaults of the tool.
func TestBodyKeepsTheExecution(t *testing.T) {
	t.Parallel()

	for _, e := range []job.Execution{profileExecution(t), {}} {
		j := fullJob(t)
		j.Spec = j.Spec.WithExecution(e)

		body, err := jobstore.EncodeJobBody(&j)
		if err != nil {
			t.Fatal(err)
		}

		var got job.Job
		if err := jobstore.DecodeJobBody(body, &got); err != nil {
			t.Fatal(err)
		}

		if got := got.Spec.Execution(); !reflect.DeepEqual(got, e) {
			t.Errorf("execution = %+v, want %+v", got, e)
		}
	}
}

// TestBodyRefusesADamagedExecution changes the stored evidence as a restore or another
// version could. The error names the field and never the value.
func TestBodyRefusesADamagedExecution(t *testing.T) {
	t.Parallel()

	j := fullJob(t)
	j.Spec = j.Spec.WithExecution(profileExecution(t))

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatal(err)
	}

	for from, to := range map[string]string{
		`"source":"profile"`:          `"source":"hostile"`,
		`"timeoutNanos":{"plan":36`:   `"timeoutNanos":{"plan":-36`,
		`"revision":3`:                `"revision":-3`,
		`"timeoutNanos":{"plan"`:      `"timeoutNanos":{"hostile"`,
		`"digest":"sha256:ab`:         `"digest":"sha256:zz`,
		`"steps":{"source":"profile"`: `"steps":{"source":"default"`,
	} {
		damaged := strings.Replace(body, from, to, 1)
		if damaged == body {
			t.Fatalf("the body has no %s", from)
		}

		var got job.Job

		err := jobstore.DecodeJobBody(damaged, &got)
		if !errors.Is(err, jobstore.ErrDamaged) || errors.Is(err, job.ErrInvalid) ||
			!strings.Contains(err.Error(), "execution") || strings.Contains(err.Error(), "hostile") {
			t.Errorf("%s: err = %v, want ErrDamaged that names the field only", to, err)
		}
	}
}

// TestLogOfRowFindsEarlierVersion proves that the store finds the version of a
// step record after a redaction moved it to the earlier versions, so a retry
// does not report the version as missing.
func TestLogOfRowFindsEarlierVersion(t *testing.T) {
	t.Parallel()

	// The literals name no field on purpose: exhaustruct requires every field
	// of a struct literal, and this test needs only the ID and the version.
	var old, cur job.LogRef
	old.ID, old.Version = "jlv-old", 1
	cur.ID, cur.Version = "jlv-cur", 2
	var step job.StepRecord
	step.Name, step.Token, step.Log, step.Earlier = "plan", 3, &cur, []job.LogRef{old}
	var phase job.Phase
	phase.Steps = []job.StepRecord{step}
	var j job.Job
	j.Phases = []job.Phase{phase}

	row := jobstore.LogRow{ID: "jlv-old", Job: "job-1", Phase: 0, Step: "plan", Token: 3, CreatedMs: 0, ExpiresMs: 0}
	got := jobstore.FindLogOfRow(&j, &row)
	if got == nil || got.ID != "jlv-old" {
		t.Fatalf("FindLogOfRow = %v, want version jlv-old", got)
	}

	row.ID = "jlv-missing"
	if got := jobstore.FindLogOfRow(&j, &row); got != nil {
		t.Fatalf("FindLogOfRow = %v, want nil for a version that the job does not hold", got)
	}
}

// TestLogOfRowRefusesAVersionOfAnotherStep proves that a row that names the step
// B and the version of the step A finds no version, in the current log and in the
// earlier versions of A.
func TestLogOfRowRefusesAVersionOfAnotherStep(t *testing.T) {
	t.Parallel()

	// The literals name no field on purpose: see TestLogOfRowFindsEarlierVersion.
	var curA, oldA, curB job.LogRef
	curA.ID, curA.Version = "jlv-a-cur", 2
	oldA.ID, oldA.Version = "jlv-a-old", 1
	curB.ID, curB.Version = "jlv-b-cur", 1

	var stepA, stepB job.StepRecord
	stepA.Name, stepA.Token, stepA.Log, stepA.Earlier = "plan", 3, &curA, []job.LogRef{oldA}
	stepB.Name, stepB.Token, stepB.Log = "apply", 3, &curB

	var phase job.Phase
	phase.Steps = []job.StepRecord{stepA, stepB}
	var j job.Job
	j.Phases = []job.Phase{phase}

	rowOf := func(id, step string, token int64) jobstore.LogRow {
		return jobstore.LogRow{ID: id, Job: "job-1", Phase: 0, Step: step, Token: token, CreatedMs: 0, ExpiresMs: 0}
	}

	tests := []struct {
		name string
		row  jobstore.LogRow
		want string
	}{
		{"own current version", rowOf("jlv-b-cur", "apply", 3), "jlv-b-cur"},
		{"current version of another step", rowOf("jlv-a-cur", "apply", 3), ""},
		{"earlier version of another step", rowOf("jlv-a-old", "apply", 3), ""},
		{"own earlier version", rowOf("jlv-a-old", "plan", 3), "jlv-a-old"},
		{"token of another record", rowOf("jlv-a-old", "plan", 4), ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := jobstore.FindLogOfRow(&j, &tt.row)
			if tt.want == "" && got != nil {
				t.Fatalf("FindLogOfRow = %v, want nil", got)
			}

			if tt.want != "" && (got == nil || got.ID != tt.want) {
				t.Fatalf("FindLogOfRow = %v, want version %s", got, tt.want)
			}
		})
	}
}

// TestBodyKeepsTheVerificationNote proves that the rule and the reason survive the body.
func TestBodyKeepsTheVerificationNote(t *testing.T) {
	t.Parallel()

	for state, note := range map[job.Verification]job.VerificationNote{
		job.VerificationVerified:   {Rule: job.RuleMergeCommit, Reason: ""},
		job.VerificationUnverified: {Rule: "", Reason: "no commit"},
	} {
		j := fullJob(t)
		j.Verification, j.VerificationNote = state, &note

		body, err := jobstore.EncodeJobBody(&j)
		if err != nil {
			t.Fatalf("EncodeJobBody = %v", err)
		}

		var got job.Job
		if err = jobstore.DecodeJobBody(body, &got); err != nil || got.VerificationNote == nil ||
			*got.VerificationNote != note {
			t.Errorf("note = %+v, %v; want %+v", got.VerificationNote, err, note)
		}
	}
}

// TestBodyChecksTheEnumValues proves that each source kind, agent mode and
// verification result that this server writes survives the body.
func TestBodyChecksTheEnumValues(t *testing.T) {
	t.Parallel()

	set := map[string]func(j *job.Job, value string){
		"source":       func(j *job.Job, value string) { j.Source = job.SourceKind(value) },
		"agent mode":   func(j *job.Job, value string) { j.AgentMode = job.AgentMode(value) },
		"verification": func(j *job.Job, value string) { j.Verification = job.Verification(value) },
	}
	read := map[string]func(j job.Job) string{
		"source":       func(j job.Job) string { return string(j.Source) },
		"agent mode":   func(j job.Job) string { return string(j.AgentMode) },
		"verification": func(j job.Job) string { return string(j.Verification) },
	}

	tests := []struct {
		field string
		value string
	}{
		{"source", string(job.SourceAPI)},
		{"source", string(job.SourceAgent)},
		{"source", string(job.SourceSelfService)},
		{"source", string(job.SourceForge)},
		{"source", string(job.SourceSchedule)},
		{"source", string(job.SourceTrigger)},
		{"agent mode", ""},
		{"agent mode", string(job.AgentModeApproveFirst)},
		{"agent mode", string(job.AgentModeReviewRequest)},
		{"agent mode", string(job.AgentModeDirect)},
		{"verification", string(job.VerificationNone)},
		{"verification", string(job.VerificationPending)},
		{"verification", string(job.VerificationVerified)},
		{"verification", string(job.VerificationUnverified)},
		{"verification", string(job.VerificationUnknown)},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %q", tt.field, tt.value), func(t *testing.T) {
			t.Parallel()

			j := fullJob(t)
			set[tt.field](&j, tt.value)

			body, err := jobstore.EncodeJobBody(&j)
			if err != nil {
				t.Fatalf("EncodeJobBody = %v", err)
			}

			var got job.Job
			if err := jobstore.DecodeJobBody(body, &got); err != nil {
				t.Fatalf("DecodeJobBody of a %s %q = %v", tt.field, tt.value, err)
			}

			if value := read[tt.field](got); value != tt.value {
				t.Fatalf("decoded %s = %q, want %q", tt.field, value, tt.value)
			}
		})
	}
}

// TestBodyRefusesDamagedEnumValues proves that a body whose source kind,
// agent mode or verification result is not one that this server writes is a
// damaged stored row: the decode wraps ErrDamaged, not job.ErrInvalid, and
// the text names the field and the job ID and never the stored value. A
// stored row is untrusted: a restore or another version may have written it.
func TestBodyRefusesDamagedEnumValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		field string
		from  string
		to    string
		value string
	}{
		{"source", `"source":"schedule"`, `"source":"bogus"`, "bogus"},
		{"agent mode", `"agentMode":"direct"`, `"agentMode":"bogus"`, "bogus"},
		{"verification", `"verification":"pending"`, `"verification":"bogus"`, "bogus"},
		{"source", `"source":"schedule"`, `"source":""`, ""},
		{"refusal reason", `"reason":"image-pull-failed"`, `"reason":"bogus"`, "bogus"},
		{"refusal reason", `"reason":"image-pull-failed"`, `"reason":""`, ""},
		{"refusal reason", `"reason":"image-pull-failed"`, `"reason":"give-back"`, "give-back"},
		{"refusal runner", `"runner":"run-1"`, `"runner":""`, ""},
		{"refusal runner", `"runner":"run-1"`, `"runner":"run <b>"`, "run <b>"},
		{"refusal runner", `"runner":"run-1"`, `"runner":"run\r\n1"`, "run\r\n1"},
		{"refusal runner", `"runner":"run-1"`, `"runner":"` + strings.Repeat("r", 65) + `"`, strings.Repeat("r", 65)},
		{"starter ID", `"startedByID":"prn-alice"`, `"startedByID":"alice"`, "alice"},
		{"ID of the person", `"principalID":"prn-1"`, `"principalID":"<b>"`, "<b>"},
		{"ID of the person", `"principalID":"prn-1"`, `"principalID":""`, ""},
		{"start credential", `"startedWith":"session"`, `"startedWith":"root"`, "root"},
		{"starter ID", `"startedByID":"prn-alice"`, `"startedByID":"prn-a b"`, "prn-a b"},
		{"starter ID", `"startedByID":"prn-alice"`, `"startedByID":"prn-"`, "prn-"},
		{"waitsFor", `"startedByID":"prn-alice"`, `"waitsFor":"<b>"`, "<b>"},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %q", tt.field, tt.value), func(t *testing.T) {
			t.Parallel()

			body := damagedBody(t, tt.from, tt.to)

			var got job.Job
			got.ID = "job-1"

			err := jobstore.DecodeJobBody(body, &got)
			if !errors.Is(err, jobstore.ErrDamaged) {
				t.Fatalf("DecodeJobBody of a %s %q = %v, want ErrDamaged", tt.field, tt.value, err)
			}

			if errors.Is(err, job.ErrInvalid) {
				t.Fatalf("DecodeJobBody of a %s %q = %v, want no job.ErrInvalid", tt.field, tt.value, err)
			}

			if !strings.Contains(err.Error(), tt.field) || !strings.Contains(err.Error(), string(got.ID)) {
				t.Fatalf("DecodeJobBody of a %s %q = %v, want the field and the job ID in the text", tt.field,
					tt.value, err)
			}

			if tt.value != "" && strings.Contains(err.Error(), tt.value) {
				t.Fatalf("DecodeJobBody of a %s %q = %v, want no stored value in the text", tt.field, tt.value, err)
			}
		})
	}
}

// TestBodyRefusesDamagedGateScope checks that a stored owner requirement
// cannot silently switch to another scope or lose its scope on restore.
func TestBodyRefusesDamagedGateScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, key, requirement string
	}{
		{"absent", "", "default/namespace/acme"},
		{"unknown level", "invalid-private-key", "default/invalid-private-key"},
		{"installation", "installation", "default/installation"},
		{"another namespace", "namespace/other", "default/namespace/other"},
		{"wrong requirement", "collection/acme/ops", "default/namespace/acme"},
		{"another unit", "unit/acme/opentofu/other", "default/unit/acme/opentofu/other"},
		{"level with no approval default", "profile/acme/prf-ops", "default/profile/acme/prf-ops"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := damagedBody(t, `"scope":"namespace/acme"`, `"scope":"`+tc.key+`"`)
			body = strings.Replace(body, "default/namespace/acme", tc.requirement, 1)

			var got job.Job

			err := jobstore.DecodeJobBody(body, &got)
			if !errors.Is(err, jobstore.ErrDamaged) || strings.Contains(err.Error(), "invalid-private-key") {
				t.Fatalf("decode = %v, want ErrDamaged without the stored value", err)
			}
		})
	}
}

// TestEncodeBodyRefusesDamagedGateScope keeps malformed gates out of new jobs.
func TestEncodeBodyRefusesDamagedGateScope(t *testing.T) {
	t.Parallel()

	j := fullJob(t)
	j.Phases[0].Gates[0].Scope = gate.Scope{}
	if _, err := jobstore.EncodeJobBody(&j); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("encode owner gate without scope = %v, want ErrInvalid", err)
	}

	scope, err := gate.UnitScope("acme", "opentofu", "net")
	if err != nil {
		t.Fatal(err)
	}

	scope, err = scope.WithUnitID("unt-other")
	if err != nil {
		t.Fatal(err)
	}

	j = fullJob(t)
	j.Phases[0].Gates[0].Scope = scope
	j.Phases[0].Gates[0].Name = string(gate.ScopedDefaultRequirement(scope))
	if _, err := jobstore.EncodeJobBody(&j); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("encode unit gate of another unit ID = %v, want ErrInvalid", err)
	}
}

// TestBodyRefusesDamagedGateWindow checks that a stored window that no rule
// allows fails the decode, so that a damaged row never loses its window.
func TestBodyRefusesDamagedGateWindow(t *testing.T) {
	t.Parallel()

	for _, field := range []string{
		`"freshAuth":-1`, `"freshAuth":1`, `"freshAuth":59`, `"freshAuth":901`, `"otherKey":300`,
	} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			var got job.Job

			err := jobstore.DecodeJobBody(damagedBody(t, `"freshAuth":300`, field), &got)
			if !errors.Is(err, jobstore.ErrDamaged) {
				t.Fatalf("decode = %v, want ErrDamaged", err)
			}
		})
	}
}

// TestEncodeBodyRefusesDamagedGateWindow keeps a window that cannot decode out
// of the store.
func TestEncodeBodyRefusesDamagedGateWindow(t *testing.T) {
	t.Parallel()

	for _, seconds := range []int{-1, 59, 901} {
		j := fullJob(t)
		j.Phases[0].Gates[0].FreshAuth = gate.FreshAuth{Set: true, Seconds: seconds}

		if _, err := jobstore.EncodeJobBody(&j); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("encode a window of %d = %v, want ErrInvalid", seconds, err)
		}
	}
}

// damagedBody returns the body of a full job with the text from replaced by
// to. A write refuses a value that this server never writes, and a stored row
// is untrusted, so the damaged body starts from one that this server writes.
func damagedBody(t *testing.T, from, to string) string {
	t.Helper()

	j := fullJob(t)

	return damagedBodyOf(t, &j, from, to)
}

// damagedBodyOf is damagedBody for the job j.
func damagedBodyOf(t *testing.T, j *job.Job, from, to string) string {
	t.Helper()

	body, err := jobstore.EncodeJobBody(j)
	if err != nil {
		t.Fatalf("EncodeJobBody = %v", err)
	}

	damaged := strings.Replace(body, from, to, 1)
	if damaged == body {
		t.Fatalf("the body has no %s member", from)
	}

	return damaged
}

// TestBodyRefusesDamagedProxyLogs is the table of the hostile proxy logs of a
// stored row. The end of a phase puts these values in an audit entry, so the
// decode and the check of a backup row both refuse them, and no text holds the
// stored value.
func TestBodyRefusesDamagedProxyLogs(t *testing.T) {
	t.Parallel()

	digest := strings.Repeat("ee", 32)

	for name, tt := range map[string]struct{ from, to string }{
		"a session with a line break":    {`"session":"rps-1"`, `"session":"x\rFAKE"`},
		"an empty session":               {`"session":"rps-1"`, `"session":""`},
		"a session that is too long":     {`"session":"rps-1"`, `"session":"` + strings.Repeat("x", 5000) + `"`},
		"a digest with a line break":     {digest, `FAKE\rvalue`},
		"a digest that is not a SHA-256": {digest, "FAKE"},
		"a negative count of allowed":    {`"allowed":7`, `"allowed":-7`},
		"a negative count of refused":    {`"refused":8`, `"refused":-8`},
		"a count above the limit":        {`"allowed":7`, `"allowed":65536001`},
		"a count at the end of int64":    {`"refused":8`, `"refused":9223372036854775807`},
		"a phase kind with a line break": {`"kind":"plan"`, `"kind":"plan\rFAKE"`},
		"an unknown phase kind":          {`"kind":"plan"`, `"kind":"FAKE"`},
		"an operation with a line break": {`"operation":"dop-1"`, `"operation":"op\rFAKE"`},
		"an operation that is too long":  {`"operation":"dop-1"`, `"operation":"` + strings.Repeat("o", 200) + `"`},
		"a mark with negative batches":   {`"allowed":7`, `"mark":{"batches":-1,"missing":0},"allowed":7`},
		"a mark with a negative count":   {`"allowed":7`, `"mark":{"batches":0,"missing":-1},"allowed":7`},
		"a mark with a huge count": {
			`"allowed":7`, `"mark":{"batches":0,"missing":9223372036854775807},"allowed":7`,
		},
		"a negative token of the session": {`"token":3,"owner":"@runner"`, `"token":-3,"owner":"@runner"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The check of the earlier attempts refuses some of these values too,
			// so the job has none.
			full := fullJob(t)
			full.Phases[0].Earlier = nil
			body := damagedBodyOf(t, &full, tt.from, tt.to)

			var got job.Job
			got.ID = "job-1"

			err := jobstore.DecodeJobBody(body, &got)
			if !errors.Is(err, jobstore.ErrDamaged) || errors.Is(err, job.ErrInvalid) {
				t.Fatalf("DecodeJobBody = %v, want ErrDamaged and no job.ErrInvalid", err)
			}

			if text := err.Error(); strings.Contains(text, "FAKE") || !strings.Contains(text, "proxy log") {
				t.Fatalf("DecodeJobBody = %v, want the check of the proxy logs and no stored value", err)
			}

			j := fullJob(t)

			var r jobstore.Row
			r.ID, r.Namespace, r.NamespaceID, r.UnitID = j.ID, "acme", j.NamespaceID, "unt-1"
			r.State, r.Version, r.Body = j.State, j.Version, body

			err = jobstore.CheckBackupRow(&r)
			if err == nil || strings.Contains(err.Error(), "FAKE") {
				t.Fatalf("CheckBackupRow = %v, want a refusal with no stored value", err)
			}
		})
	}
}

// TestEncodeBodyRefusesAProxyLogThatDoesNotDecode proves that a write never
// stores a proxy log that a later read refuses.
func TestEncodeBodyRefusesAProxyLogThatDoesNotDecode(t *testing.T) {
	t.Parallel()

	j := fullJob(t)

	for i := range j.Phases {
		for k := range j.Phases[i].ProxyLogs {
			j.Phases[i].ProxyLogs[k].Counts.Allowed = -1
		}
	}

	if _, err := jobstore.EncodeJobBody(&j); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("EncodeJobBody = %v, want job.ErrInvalid", err)
	}
}

// TestEncodeBodyRefusesUnknownEnumValues proves that a write of a source
// kind, an agent mode or a verification result that this server never writes
// fails with job.ErrInvalid: the write never stores a row that cannot decode.
func TestEncodeBodyRefusesUnknownEnumValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		field string
		value string
	}{
		{"source", "bogus"},
		{"agent mode", "bogus"},
		{"verification", "bogus"},
		{"source", ""},
		{"waitsFor", "<b>"},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %q", tt.field, tt.value), func(t *testing.T) {
			t.Parallel()

			j := fullJob(t)

			switch tt.field {
			case "source":
				j.Source = job.SourceKind(tt.value)
			case "agent mode":
				j.AgentMode = job.AgentMode(tt.value)
			case "verification":
				j.Verification = job.Verification(tt.value)
			case "waitsFor":
				j.WaitsFor = tt.value
			default:
				t.Fatalf("unknown field %q", tt.field)
			}

			if _, err := jobstore.EncodeJobBody(&j); !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("EncodeJobBody of a %s %q = %v, want job.ErrInvalid", tt.field, tt.value, err)
			}
		})
	}
}

// TestBodyHidesTheHolderOfAJobThatDoesNotWait proves that a job with no wait shows
// no holder, also when its body kept one: the cancel of a job that a server cannot
// read changes the row and not the body.
func TestBodyHidesTheHolderOfAJobThatDoesNotWait(t *testing.T) {
	t.Parallel()

	j := fullJob(t)
	j.WaitsFor = "job-2"

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeJobBody = %v", err)
	}

	for wait, want := range map[job.WaitReason]string{job.WaitNone: "", job.WaitUnitBusy: "job-2"} {
		var got job.Job

		got.Wait = wait
		if err := jobstore.DecodeJobBody(body, &got); err != nil || got.WaitsFor != want {
			t.Fatalf("job that waits at %q = waits for %q, %v; want %q", wait, got.WaitsFor, err, want)
		}
	}
}

// TestBodyRefusesDamagedBodies proves that a body that is not valid JSON, or
// names a unit that is not valid, is an error and never a job: the body can
// come from a restored backup.
func TestBodyRefusesDamagedBodies(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"not JSON":          "{",
		"empty":             "",
		"unit with no tool": `{"spec":{"unit":{"tool":"","namespace":"acme","name":"net","unitID":"u"}}}`,
		"unit in a namespace that is not valid": `{"spec":{"unit":{"tool":"opentofu","namespace":"A B","name":"n",` +
			`"unitID":"u"}}}`,
		"a type that does not fit": `{"spec":{"unit":7}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var j job.Job
			if err := jobstore.DecodeJobBody(body, &j); err == nil {
				t.Fatalf("DecodeBody(%s) = nil, want an error", strings.TrimSpace(body))
			}
		})
	}
}

// TestBodyRefusesDamagedAttempts proves that the encode and the decode each refuse an
// earlier attempt that no replan writes. A client uses the step count as a position in
// the step records. Each case fails when its part of the check in wholeAttempts is
// removed.
func TestBodyRefusesDamagedAttempts(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(p *job.Phase)
		whole  bool
	}{
		"rising totals":           {func(*job.Phase) {}, true},
		"negative claims":         {func(p *job.Phase) { p.Earlier[0].Claims = -7 }, false},
		"negative steps":          {func(p *job.Phase) { p.Earlier[0].Steps = -1 }, false},
		"claims that go down":     {func(p *job.Phase) { p.Earlier[1].Claims = 0 }, false},
		"steps that go down":      {func(p *job.Phase) { p.Earlier[0].Steps, p.Earlier[1].Steps = 1, 0 }, false},
		"more steps than records": {func(p *job.Phase) { p.Earlier[1].Steps = 999 }, false},
		"more claims than the phase": {
			func(p *job.Phase) { p.Earlier[1].Claims = 999 }, false,
		},
		"no time of the replan": {func(p *job.Phase) { p.Earlier[1].ReplacedAt = time.Time{} }, false},
		"an apply phase":        {func(p *job.Phase) { p.Kind = job.PhaseApply }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := fullJob(t)
			p := &j.Phases[0]
			p.Kind, p.Claims, p.Steps = job.PhasePlan, 2, p.Steps[:1]
			p.Earlier = []job.PhaseAttempt{p.Earlier[0], p.Earlier[0]}
			p.Earlier[0].Claims, p.Earlier[0].Steps = 1, 0
			p.Earlier[1].Claims, p.Earlier[1].Steps = 2, 1

			whole := encodedBody(t, &j)

			tc.change(p)

			if _, err := jobstore.EncodeJobBody(&j); (err == nil) != tc.whole ||
				!tc.whole && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("EncodeJobBody = %v, want whole = %t", err, tc.whole)
			}

			var got job.Job
			if err := jobstore.DecodeJobBody(damageAttempts(t, whole, p), &got); (err == nil) != tc.whole ||
				!tc.whole && !errors.Is(err, jobstore.ErrDamaged) {
				t.Fatalf("DecodeJobBody = %v, want whole = %t", err, tc.whole)
			}
		})
	}
}

// encodedBody returns the stored body of j.
func encodedBody(t *testing.T, j *job.Job) string {
	t.Helper()

	body, err := jobstore.EncodeJobBody(j)
	if err != nil {
		t.Fatalf("EncodeJobBody = %v", err)
	}

	return body
}

// damageAttempts returns body with the kind and the earlier attempts of p in its first
// phase, as a restore could write it, without the check of the encode.
func damageAttempts(t *testing.T, body string, p *job.Phase) string {
	t.Helper()

	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("read the body: %v", err)
	}

	phases, ok := doc["phases"].([]any)
	if !ok {
		t.Fatal("the body has no phases")
	}

	phase, ok := phases[0].(map[string]any)
	if !ok {
		t.Fatal("the first phase is no object")
	}

	attempts, ok := phase["earlierAttempts"].([]any)
	if !ok || len(attempts) != len(p.Earlier) {
		t.Fatal("the first phase has other attempts")
	}

	phase["kind"] = string(p.Kind)

	for i := range attempts {
		a, ok := attempts[i].(map[string]any)
		if !ok {
			t.Fatal("an attempt is no object")
		}

		a["claims"], a["steps"], a["replacedAt"] = p.Earlier[i].Claims, p.Earlier[i].Steps, p.Earlier[i].ReplacedAt
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("write the body: %v", err)
	}

	return string(raw)
}

// TestDamageReasonNamesTheKindOnly proves that the reason of a damaged row is
// one fixed text for each kind of damage: it never echoes a value of the
// stored body, which the error of the decode carries. A reason reaches a log
// line and an API answer.
func TestDamageReasonNamesTheKindOnly(t *testing.T) {
	t.Parallel()

	// A value that a body of another version of the server could hold. It
	// must not reach a log or an API answer.
	const stored = "top-secret-stored-value"

	unit := `"unit":{"tool":"opentofu","namespace":"acme","name":"net","unitID":"u"}`

	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"not JSON": {`{"spec":`, "the body is not JSON"},
		"a source that this version does not know": {
			`{"spec":{` + unit + `},"source":"` + stored + `"}`,
			"the body holds a value that this version does not know",
		},
		"an agent mode that this version does not know": {
			`{"spec":{` + unit + `},"source":"api","agentMode":"` + stored + `"}`,
			"the body holds a value that this version does not know",
		},
		"a verification that this version does not know": {
			`{"spec":{` + unit + `},"source":"api","verification":"` + stored + `"}`,
			"the body holds a value that this version does not know",
		},
		"a unit reference that this version does not know": {
			`{"spec":{"unit":{"tool":"","namespace":"acme","name":"net","unitID":"u"}},"source":"api"}`,
			"the body holds a unit reference that this version does not know",
		},
		"a trigger reference that is not valid": {
			`{"spec":{` + unit + `},"source":"api","trigger":{"id":"","saver":""}}`,
			"the body holds a trigger reference that is not valid",
		},
		"an intent with no digest": {
			`{"spec":{` + unit + `},"source":"api","intent":{"branch":"` + stored + `","changes":""}}`,
			"the body holds a delivery intent, a record of no push or a cleanup that is not valid",
		},
		"an intent with a line break": {
			`{"spec":{` + unit + `},"source":"api","intent":{"branch":"` + stored + `\n","changes":"x"}}`,
			"the body holds a delivery intent, a record of no push or a cleanup that is not valid",
		},
		"a cleanup state that this version does not know": {
			`{"spec":{` + unit + `},"source":"api","cleanup":{"state":"` + stored + `"}}`,
			"the body holds a delivery intent, a record of no push or a cleanup that is not valid",
		},
		"a verified job with a rule that this version does not know": {
			`{"spec":{` + unit + `},"source":"api","verification":"verified","verificationNote":{"rule":"` + stored + `"}}`,
			"the body holds a verification note that is not valid",
		},
		"a verification reason with a line break": {
			`{"spec":{` + unit + `},"source":"api","verification":"unknown","verificationNote":{"reason":"` + stored +
				`\n"}}`,
			"the body holds a verification note that is not valid",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var j job.Job

			err := jobstore.DecodeJobBody(tc.body, &j)
			if err == nil {
				t.Fatalf("DecodeJobBody(%s) = nil, want an error", tc.body)
			}

			reason := jobstore.DamageReason(err)
			if reason != tc.want {
				t.Fatalf("DamageReason = %q, want %q", reason, tc.want)
			}

			if strings.Contains(reason, stored) {
				t.Fatalf("the reason %q holds a value of the body", reason)
			}
		})
	}
}

// TestBodyNoPush reads the record of a push that made no commit from a stored row. A row that a
// person or a restore changed must not hide a push: a record that contradicts the job, or
// that is not whole, makes the row damaged.
func TestBodyNoPush(t *testing.T) {
	t.Parallel()

	const (
		push     = `"executor":"write-back","delivery":"direct-push"`
		intent   = `,"intent":{"branch":"main","changes":"sha256:aa"}`
		delivery = `,"delivery":{"delivery":"direct-push","commit":"c0ffee","branch":"main"}`
		record   = `,"noPush":{"cause":"refused","token":3,"at":"2026-12-27T08:00:00Z"}`
		started  = `"startedAt":"2026-12-27T07:59:00Z"`
	)

	// deliver returns a deliver phase with one record of the commit step for each of steps.
	deliver := func(steps ...string) string {
		for i := range steps {
			steps[i] = `{"name":"commit",` + steps[i] + `}`
		}

		return `,"phases":[{"kind":"deliver","steps":[` + strings.Join(steps, ",") + `]}]`
	}
	own := deliver(`"token":3,` + started)

	for name, tc := range map[string]struct {
		spec, rest string
		state      job.State
		damaged    bool
	}{
		"a whole record":                      {push, intent + record + own, job.StateCanceled, false},
		"a failed job":                        {push, intent + record + own, job.StateFailed, false},
		"a job that runs":                     {push, intent + record + own, job.StateRunning, true},
		"a job that waits for its next claim": {push, intent + record + own, job.StateDispatched, true},
		"no intent":                           {push, record + own, job.StateCanceled, true},
		"a delivery too":                      {push, intent + delivery + record + own, job.StateCanceled, true},
		"a review request": {
			`"executor":"write-back","delivery":"review-request"`, intent + record + own, job.StateCanceled, true,
		},
		"a runner job": {
			`"executor":"runner","delivery":"direct-push"`, intent + record + own, job.StateCanceled, true,
		},
		"no phase": {push, intent + record, job.StateCanceled, true},
		"no step":  {push, intent + record + deliver(), job.StateCanceled, true},
		"the step of another claim": {
			push, intent + record + deliver(`"token":7,`+started), job.StateCanceled, true,
		},
		"a second claim": {
			push, intent + record + deliver(`"token":3,`+started, `"token":7,`+started), job.StateCanceled, true,
		},
		"a commit step that ended": {
			push, intent + record + deliver(`"token":3,`+started+`,"finishedAt":"2026-12-27T08:00:00Z"`),
			job.StateCanceled, true,
		},
		"an unknown cause": {
			push, intent + strings.Replace(record, "refused", "lost", 1) + own, job.StateCanceled, true,
		},
		"no token": {push, intent + strings.Replace(record, `"token":3,`, "", 1) + own, job.StateCanceled, true},
		"no time": {
			push, intent + strings.Replace(record, `,"at":"2026-12-27T08:00:00Z"`, "", 1) + own, job.StateCanceled, true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body := `{"spec":{"unit":{"tool":"opentofu","namespace":"acme","name":"net","unitID":"u"},` + tc.spec +
				`},"source":"api"` + tc.rest + `}`

			var j job.Job

			j.State = tc.state

			err := jobstore.DecodeJobBody(body, &j)
			if tc.damaged {
				wantDamagedPush(t, err)

				return
			}

			if err != nil || j.NoPush == nil {
				t.Fatalf("DecodeJobBody = %v, record = %+v, want the record", err, j.NoPush)
			}

			again, err := jobstore.EncodeJobBody(&j)
			if err != nil || !strings.Contains(again, record[1:]) {
				t.Fatalf("EncodeJobBody = %s, %v, want the same record", again, err)
			}
		})
	}
}

// wantDamagedPush fails t unless err makes the row damaged with the reason of its write-back records.
func wantDamagedPush(t *testing.T, err error) {
	t.Helper()

	const want = "the body holds a delivery intent, a record of no push or a cleanup that is not valid"
	if err == nil || jobstore.DamageReason(err) != want {
		t.Fatalf("DecodeJobBody = %v, want the reason %q", err, want)
	}
}

// TestBodyRefusesAHiddenRuneInTheUnitName proves that a stored row whose unit
// name holds a line break or a text-direction or separator character is a
// damaged row. The audit reason and the logs name this unit, so a stored
// name must not hold a character that changes how the text reads.
func TestBodyRefusesAHiddenRuneInTheUnitName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		json string
	}{
		{name: "CR", json: `net\rx`},
		{name: "LF", json: `net\nx`},
		{name: "U+202E", json: `net\u202ex`},
		{name: "U+2028", json: `net\u2028x`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body := damagedBody(t, `"name":"net"`, `"name":"`+tt.json+`"`)

			j := fullJob(t)
			r := jobstore.Row{
				ID: j.ID, Namespace: "acme", NamespaceID: j.NamespaceID, UnitID: "unt-1", Seq: 1, State: j.State,
				Wait: j.Wait, Phase: j.Current, Changes: false, Operation: "", Key: j.IdempotencyKey,
				Version: j.Version, Body: body, CreatedMs: j.CreatedAt.UnixMilli(), UpdatedMs: j.UpdatedAt.UnixMilli(),
				StateChangedMs: 0,
			}

			if _, err := jobstore.RowToJob(&r); !errors.Is(err, jobstore.ErrDamaged) {
				t.Fatalf("RowToJob with %s in the unit name = %v, want ErrDamaged", tt.name, err)
			}
		})
	}
}

// TestRowMustAgreeWithItsBody proves that a row whose columns name another
// namespace or another unit than its body is refused: each layer of the
// fence and of the one-change rule reads a different copy of these values.
func TestRowMustAgreeWithItsBody(t *testing.T) {
	t.Parallel()

	j := fullJob(t)

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	row := func(ns, unit string) jobstore.Row {
		return jobstore.Row{
			ID: j.ID, Namespace: namespace.Name(ns), NamespaceID: j.NamespaceID, UnitID: unit, Seq: 1, State: j.State,
			Wait: j.Wait, Phase: j.Current, Changes: false, Operation: "", Key: j.IdempotencyKey, Version: j.Version,
			Body: body, CreatedMs: j.CreatedAt.UnixMilli(), UpdatedMs: j.UpdatedAt.UnixMilli(),
			StateChangedMs: 0,
		}
	}

	agreeing := row("acme", "unt-1")
	if _, err := jobstore.RowToJob(&agreeing); err != nil {
		t.Fatalf("JobOf of a row that agrees = %v", err)
	}

	for name, r := range map[string]jobstore.Row{
		"another namespace": row("beta", "unt-1"),
		"another unit":      row("acme", "unt-2"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := jobstore.RowToJob(&r); !errors.Is(err, jobstore.ErrDamaged) {
				t.Fatalf("JobOf = %v, want ErrDamaged", err)
			}
		})
	}
}

// TestBodyKeepsThePurpose proves that the purpose of a job survives the body:
// the drift store reads it to tell a drift check from any other job, and a job
// that an older server stored has none.
func TestBodyKeepsThePurpose(t *testing.T) {
	t.Parallel()

	for _, purpose := range []job.Purpose{job.PurposeNone, job.PurposeDriftCheck} {
		j := fullJob(t)
		j.Spec.Purpose = purpose

		body, err := jobstore.EncodeJobBody(&j)
		if err != nil {
			t.Fatalf("EncodeBody = %v", err)
		}

		var got job.Job
		if err := jobstore.DecodeJobBody(body, &got); err != nil {
			t.Fatalf("DecodeBody = %v", err)
		}

		if got.Spec.Purpose != purpose {
			t.Errorf("purpose = %q, want %q", got.Spec.Purpose, purpose)
		}
	}

	// A body without the member, as an older server wrote it, has no purpose.
	j := fullJob(t)

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	old := strings.Replace(body, `"purpose":"",`, "", 1)
	if old == body {
		t.Fatal("the body has no purpose member to remove")
	}

	var got job.Job
	if err := jobstore.DecodeJobBody(old, &got); err != nil || got.Spec.Purpose != job.PurposeNone {
		t.Fatalf("DecodeBody of an old body = purpose %q, %v; want none", got.Spec.Purpose, err)
	}
}

// TestJobBodyRefProtected proves that the body keeps the ref-protected flag of
// the spec in both values, and that a body with no flag decodes as false.
func TestJobBodyRefProtected(t *testing.T) {
	t.Parallel()

	for _, protected := range []bool{true, false} {
		j := fullJob(t)
		j.Spec.RefProtected = protected

		body, err := jobstore.EncodeJobBody(&j)
		if err != nil {
			t.Fatalf("EncodeBody = %v", err)
		}

		var got job.Job
		if err := jobstore.DecodeJobBody(body, &got); err != nil {
			t.Fatalf("DecodeBody = %v", err)
		}

		if got.Spec.RefProtected != protected {
			t.Errorf("RefProtected = %v, want %v", got.Spec.RefProtected, protected)
		}

		if strings.Contains(body, `"refProtected"`) != protected {
			t.Errorf("body %q: refProtected member present = %v, want %v", body, !protected, protected)
		}
	}

	// A body with no member, as a body written before the flag, is false.
	j := fullJob(t)

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("EncodeBody = %v", err)
	}

	var got job.Job
	if err := jobstore.DecodeJobBody(body, &got); err != nil || got.Spec.RefProtected {
		t.Fatalf("DecodeBody with no flag = %v, %v; want false", got.Spec.RefProtected, err)
	}
}

// TestBodyRefusesAnUnitIDThatIsNotAStableID proves that a stored row with a
// unit ID that has a hidden rune, free text or a wrong size is damaged. An
// empty ID is allowed: the reference has no stable ID then.
func TestBodyRefusesAnUnitIDThatIsNotAStableID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		id     string
		damage bool
	}{
		{name: "empty", id: "", damage: false},
		{name: "stable ID", id: "unt-abc123", damage: false},
		{name: "LF", id: "unt-1\nFORGED", damage: true},
		{name: "CR", id: "unt-1\rx", damage: true},
		{name: "U+202E", id: "unt-1" + string(rune(0x202e)) + "x", damage: true},
		{name: "U+2028", id: "unt-1" + string(rune(0x2028)) + "x", damage: true},
		{name: "spaces", id: "unt 1 and a sentence", damage: true},
		{name: "too long", id: "unt-" + strings.Repeat("a", 65), damage: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idJSON, err := json.Marshal(tt.id)
			if err != nil {
				t.Fatalf("Marshal = %v", err)
			}

			// The row column holds the same ID as the body, so that only the check
			// of the ID can refuse the row.
			// The job has no profile, because the pin of a unit holds the ID too.
			j := fullJob(t)
			j.Spec.Profiles = nil

			body, err := jobstore.EncodeJobBody(&j)
			if err != nil {
				t.Fatalf("EncodeBody = %v", err)
			}

			body = strings.Replace(body, `"unitID":"unt-1"`, `"unitID":`+string(idJSON), 1)
			r := jobstore.Row{
				ID: j.ID, Namespace: "acme", NamespaceID: j.NamespaceID, UnitID: tt.id, Seq: 1, State: j.State,
				Wait: j.Wait, Phase: j.Current, Changes: false, Operation: "", Key: j.IdempotencyKey,
				Version: j.Version, Body: body, CreatedMs: j.CreatedAt.UnixMilli(), UpdatedMs: j.UpdatedAt.UnixMilli(),
				StateChangedMs: 0,
			}

			_, err = jobstore.RowToJob(&r)
			if got := errors.Is(err, jobstore.ErrDamaged); got != tt.damage {
				t.Fatalf("RowToJob with unit ID %q = %v, want damaged %v", tt.id, err, tt.damage)
			}
		})
	}
}

// TestCheckBackupRowTakesTheLeftOutBodyOnlyOfAnEndedJob proves that the check of a backup
// row refuses the short body of a left out job for a job that did not end. A restored
// job with that body cannot run, and nothing can read its state.
func TestCheckBackupRowTakesTheLeftOutBodyOnlyOfAnEndedJob(t *testing.T) {
	t.Parallel()

	for _, state := range append(job.States(), "", "exploded") {
		var r jobstore.Row

		r.ID, r.Namespace, r.NamespaceID, r.UnitID = "job-1", "acme", "ns-1", "unt-1"
		r.State, r.Version, r.Body = state, 1, backup.LeftOutJobBody

		err := jobstore.CheckBackupRow(&r)
		if _, damaged := errors.AsType[*backup.DamagedJobError](err); damaged == state.Terminal() {
			t.Errorf("CheckBackupRow of the state %q = %v, want a refusal: %t", state, err, !state.Terminal())
		}
	}
}

// TestCheckBackupRowRefusesTheIDsOfALeftOutJob proves that the short body does not take
// a row past the checks of its IDs. The error names the reason and holds no control
// character of the row.
func TestCheckBackupRowRefusesTheIDsOfALeftOutJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		job    job.ID
		unit   string
		damage bool
	}{
		{name: "stable IDs", job: "job-1", unit: "unt-abc123", damage: false},
		{name: "empty unit ID", job: "job-1", unit: "", damage: false},
		{name: "unit LF", job: "job-1", unit: "unt-1\nFORGED", damage: true},
		{name: "unit CR", job: "job-1", unit: "unt-1\rx", damage: true},
		{name: "unit U+202E", job: "job-1", unit: "unt-1" + string(rune(0x202e)) + "x", damage: true},
		{name: "unit U+2028", job: "job-1", unit: "unt-1" + string(rune(0x2028)) + "x", damage: true},
		{name: "unit free text", job: "job-1", unit: "unt 1 and a sentence", damage: true},
		{name: "unit too long", job: "job-1", unit: "unt-" + strings.Repeat("a", 65), damage: true},
		{name: "empty job ID", job: "", unit: "unt-1", damage: true},
		{name: "job ESC", job: "job-1\x1b[2J", unit: "unt-1", damage: true},
		{name: "job LF", job: "job-1\nFORGED", unit: "unt-1", damage: true},
		{name: "job with no prefix", job: "unt-1", unit: "unt-1", damage: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var r jobstore.Row

			r.ID, r.Namespace, r.NamespaceID, r.UnitID = tt.job, "acme", "ns-1", tt.unit
			r.State, r.Version, r.Body = job.StateCanceled, 1, backup.LeftOutJobBody

			err := jobstore.CheckBackupRow(&r)
			if !tt.damage {
				if err != nil {
					t.Fatalf("CheckBackupRow = %v, want nil", err)
				}

				return
			}

			if _, ok := errors.AsType[*backup.DamagedJobError](err); !ok {
				t.Fatalf("CheckBackupRow = %v, want a damaged job", err)
			}

			if text := err.Error(); !strings.Contains(text, backup.ReasonLeftOutRowID) ||
				strings.ContainsFunc(text, ident.IsHiddenRune) {
				t.Fatalf("CheckBackupRow = %q, want the reason and no hidden character", text)
			}
		})
	}
}

func TestJobBodyRefusesStandardOutput(t *testing.T) {
	t.Parallel()
	for _, fields := range []string{
		`"standardOutput":true`, `"standardOutput":false`, `"standardOutput":true,"path":""`,
		`"standardOutput":true,"args":null`, `"path":"plan","args":["true"]`,
	} {
		body := damagedBody(t, `"path":"plan.json"`, fields)
		var j job.Job
		if err := jobstore.DecodeJobBody(body, &j); err == nil {
			t.Errorf("accepted %s", fields)
		}
	}
	j := fullJob(t)
	for _, o := range []job.Output{job.StandardOutput(), job.FileOutput(job.OutputPlanDisplay, ""), job.ProgramOutput(nil)} {
		j.Spec.Steps[0].Outputs = []job.Output{o}
		if _, err := jobstore.EncodeJobBody(&j); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("encode = %v", err)
		}
	}
}
