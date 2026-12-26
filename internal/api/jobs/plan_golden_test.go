package jobs_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/pulumiplan"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPlanSummaryAnswers compares the whole answer with a golden file, for a
// real plan of each tool and for a plan with sensitive values that are unknown
// in a part and in full. The console uses these files as its test data.
func TestPlanSummaryAnswers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, object, plan string }{
		{"opentofu", "opentofu:acme/net", "../../tofuplan/testdata/summary/plan.json"},
		{"pulumi", "pulumi:acme/net/prod", "../../pulumiplan/testdata/preview.json"},
		{"opentofu-hidden-part", "opentofu:acme/net", "testdata/hidden-part-plan.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			plan, err := os.ReadFile(filepath.Clean(tc.plan))
			if err != nil {
				t.Fatal(err)
			}

			obj, err := identity.ParseObject(tc.object)
			if err != nil {
				t.Fatal(err)
			}

			j := runningJob(t, testJob)
			j.Spec.Unit = obj.WithUnitID(testUnit)

			h := newWorkerHandler(t, newAuthorizer(
				string(identity.ActionNamespaceRead)+" acme", string(identity.ActionJobRead)+" "+tc.object,
				string(identity.ActionJobReadPlans)+" "+tc.object,
			), handlerDeps{
				jobs: newFakeJobs(j), units: nil, starter: nil, entries: nil, artifacts: plansOf(string(plan)),
				planReaders: []plansummary.PlanReader{tofuplan.SummaryReader{}, pulumiplan.SummaryReader{}},
				logs:        nil, cursors: nil,
			}, nil)

			rec, _ := getPlan(t, h, "")

			var got bytes.Buffer
			if err = json.Indent(&got, rec.Body.Bytes(), "", "  "); err != nil {
				t.Fatal(err)
			}

			checkPlanAnswer(t, filepath.Join("testdata", "plan-summary", tc.name+".json"), got.Bytes())
		})
	}
}

func checkPlanAnswer(t *testing.T, golden string, got []byte) {
	t.Helper()

	want, err := os.ReadFile(filepath.Clean(golden))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, want) {
		t.Errorf("the answer is not %s. If the change is correct, write this text to the file:\n%s", golden, got)
	}
}
