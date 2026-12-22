package workspace_test

import (
	"encoding/json"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
)

// taintedObject is the current object of an instance with a taint.
func taintedObject(id string) string {
	return strings.Replace(instanceObject(id, ""), `{`, `{"status":"tainted","private":"old",`, 1)
}

// instanceMembers returns the status and the private data of the current object
// of the resource name.
func instanceMembers(t *testing.T, body, name string) [2]string {
	t.Helper()

	type object struct {
		Status  string `json:"status"`
		Private string `json:"private"`
	}

	type resource struct {
		Name      string   `json:"name"`
		Instances []object `json:"instances"`
	}

	var doc struct {
		Resources []resource `json:"resources"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode state: %v", err)
	}

	for _, r := range doc.Resources {
		if r.Name == name && len(r.Instances) == 1 {
			return [2]string{r.Instances[0].Status, r.Instances[0].Private}
		}
	}

	t.Fatalf("no single instance of %s in %s", name, body)

	return [2]string{}
}

// TestMergeStateUpload_ClaimedInstanceMembers proves that a merge takes each
// member of a claimed instance from the upload, also when its attributes do not
// change. A replaced instance can get the same attributes: a kept taint would
// replace it again. An instance outside the claim keeps its stored members.
func TestMergeStateUpload_ClaimedInstanceMembers(t *testing.T) {
	t.Parallel()

	plain, tainted := [2]string{"", ""}, [2]string{"tainted", "old"}

	for name, tc := range map[string]struct {
		baseA, a string
		want     [2]string
	}{
		"the apply removes the taint": {taintedObject("a0"), instanceObject("a0", ""), plain},
		"the apply adds a taint":      {instanceObject("a0", ""), taintedObject("a0"), tainted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			pushPairBase(t, f, deposedState(tc.baseA, taintedObject("b0")))

			var in mergeInput

			in.job = "job-a"
			in.content = strings.Replace(deposedState(tc.a, instanceObject("b0", "")), `"serial":1`, `"serial":2`, 1)

			sv, err := mergeUpload(t.Context(), t, f, in)
			if err != nil {
				t.Fatalf("merge = %v", err)
			}

			body := readBody(t, f, sv)
			if got := instanceMembers(t, body, "a"); got != tc.want {
				t.Errorf("members of the claimed instance = %v, want %v", got, tc.want)
			}

			if got := instanceMembers(t, body, "b"); got != tainted {
				t.Errorf("members of the instance outside the claim = %v, want %v", got, tainted)
			}
		})
	}
}
