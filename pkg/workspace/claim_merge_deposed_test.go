package workspace_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// deposedState returns a state with the objects of null_resource.a and
// null_resource.b.
func deposedState(a, b string) string {
	resource := func(name, objects string) string {
		return `{"mode":"managed","type":"null_resource","name":"` + name +
			`","provider":"provider[\"registry.opentofu.org/hashicorp/null\"]","instances":[` + objects + `]}`
	}

	return `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[` +
		resource("a", a) + `,` + resource("b", b) + `]}`
}

// instanceObject returns one object of an instance. An empty deposed key makes
// the current object.
func instanceObject(id, deposed string) string {
	if deposed != "" {
		deposed = `"deposed":"` + deposed + `",`
	}

	return `{"schema_version":0,` + deposed + `"attributes":{"id":"` + id + `"}}`
}

// objectIDs returns the resource, the deposed key and the ID of each object of
// a state, sorted.
func objectIDs(t *testing.T, body string) []string {
	t.Helper()

	type object struct {
		Deposed    string            `json:"deposed"`
		Attributes map[string]string `json:"attributes"`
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

	var out []string

	for _, r := range doc.Resources {
		for _, o := range r.Instances {
			out = append(out, r.Name+"/"+o.Deposed+"/"+o.Attributes["id"])
		}
	}

	slices.Sort(out)

	return out
}

// TestMergeStateUpload_DeposedObjects proves that a merge keeps each object of
// an instance. An instance has a deposed object when an apply made the new
// object and could not destroy the old one. A lost deposed object is a real
// resource that no state holds any more. The current object comes before the
// deposed one in one resource and after it in the other.
func TestMergeStateUpload_DeposedObjects(t *testing.T) {
	t.Parallel()

	var (
		baseA = instanceObject("a0", "") + "," + instanceObject("a-old", "0000000a")
		baseB = instanceObject("b-old", "0000000b") + "," + instanceObject("b0", "")
	)

	for name, tc := range map[string]struct {
		a, b string
		want []string
		err  error
	}{
		"the claimed instance changes and keeps its deposed object": {
			a:    instanceObject("a1", "") + "," + instanceObject("a-old", "0000000a"),
			b:    baseB,
			want: []string{"a//a1", "a/0000000a/a-old", "b//b0", "b/0000000b/b-old"},
		},
		"the apply destroys the deposed object of the claimed instance": {
			a: instanceObject("a0", ""), b: baseB,
			want: []string{"a//a0", "b//b0", "b/0000000b/b-old"},
		},
		"the apply deposes one more object of the claimed instance": {
			a:    instanceObject("a1", "") + "," + instanceObject("a0", "0000000c") + "," + instanceObject("a-old", "0000000a"),
			b:    baseB,
			want: []string{"a//a1", "a/0000000a/a-old", "a/0000000c/a0", "b//b0", "b/0000000b/b-old"},
		},
		"the current object is gone and the deposed one stays": {
			a: instanceObject("a-old", "0000000a"), b: baseB,
			want: []string{"a/0000000a/a-old", "b//b0", "b/0000000b/b-old"},
		},
		"the upload drops a deposed object outside the claim": {
			a: instanceObject("a1", ""), b: instanceObject("b0", ""), err: workspace.ErrOutsideClaim,
		},
		"the upload deposes the current object outside the claim": {
			a: instanceObject("a1", ""), b: instanceObject("b0", "0000000b"), err: workspace.ErrOutsideClaim,
		},
		"the upload adds a second object outside the claim": {
			a: instanceObject("a1", ""), b: instanceObject("evil", "") + "," + baseB, err: workspace.ErrOutsideClaim,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			base := pushPairBase(t, f, deposedState(baseA, baseB))

			var in mergeInput

			in.job, in.content = "job-a", strings.Replace(deposedState(tc.a, tc.b), `"serial":1`, `"serial":2`, 1)

			sv, err := mergeUpload(t.Context(), t, f, in)
			if !errors.Is(err, tc.err) {
				t.Fatalf("merge = %v, want %v", err, tc.err)
			}

			if tc.err != nil {
				if cur, curErr := f.svc.Current(t.Context(), f.ws.ID); curErr != nil || cur.ID != base.ID {
					t.Fatalf("current = %s, %v, want the base %s", cur.ID, curErr, base.ID)
				}

				return
			}

			if got := objectIDs(t, readBody(t, f, sv)); !slices.Equal(got, tc.want) {
				t.Fatalf("objects = %v, want %v", got, tc.want)
			}
		})
	}
}
