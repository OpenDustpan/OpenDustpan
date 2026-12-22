package workspace_test

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// withMember returns the current object of an instance with the member set.
func withMember(t *testing.T, id, member string) string {
	t.Helper()

	object := decodeObject(t, instanceObject(id, ""))
	maps.Copy(object, decodeObject(t, `{`+member+`}`))

	data, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("encode object: %v", err)
	}

	return string(data)
}

// TestMergeStateUpload_ClaimedInstanceMembers proves that a merge takes each
// member of a claimed instance from the upload, also when its attributes do not
// change, and also a member that the server does not know. A replaced instance
// can get the same attributes: a kept taint would replace it again.
func TestMergeStateUpload_ClaimedInstanceMembers(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ base, upload string }{
		"the apply removes the taint": {withMember(t, "a0", `"status":"tainted"`), instanceObject("a0", "")},
		"the apply adds a taint":      {instanceObject("a0", ""), withMember(t, "a0", `"status":"tainted"`)},
		"private data":                {withMember(t, "a0", `"private":"old"`), withMember(t, "a0", `"private":"new"`)},
		"schema version":              {withMember(t, "a0", `"schema_version":0`), withMember(t, "a0", `"schema_version":1`)},
		"dependencies":                {instanceObject("a0", ""), withMember(t, "a0", `"dependencies":["null_resource.b"]`)},
		"sensitive paths": {
			instanceObject("a0", ""),
			withMember(t, "a0", `"sensitive_attributes":[[{"type":"get_attr","value":"id"}]]`),
		},
		"create before destroy": {instanceObject("a0", ""), withMember(t, "a0", `"create_before_destroy":true`)},
		"an unknown member":     {instanceObject("a0", ""), withMember(t, "a0", `"later_member":{"x":1}`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body, err := mergeMembers(t, deposedState(tc.base, instanceObject("b0", "")),
				deposedState(tc.upload, instanceObject("b0", "")))
			if err != nil {
				t.Fatalf("merge = %v", err)
			}

			if got, want := instanceOf(t, body, "a"), decodeObject(t, tc.upload); !reflect.DeepEqual(got, want) {
				t.Errorf("claimed instance = %v, want %v", got, want)
			}
		})
	}
}

// TestMergeStateUpload_UnclaimedInstanceMembers proves that a merge keeps the
// stored form of an instance outside the claim for the members that OpenTofu
// writes again by itself, and refuses the upload for each other member. A
// difference that the merge dropped with no error would be a silent loss.
func TestMergeStateUpload_UnclaimedInstanceMembers(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		member string
		want   error
	}{
		"private data":          {`"private":"new"`, nil},
		"schema version":        {`"schema_version":1`, nil},
		"dependencies":          {`"dependencies":["null_resource.a"]`, nil},
		"create before destroy": {`"create_before_destroy":true`, nil},
		"sensitive paths":       {`"sensitive_attributes":[[{"type":"get_attr","value":"id"}]]`, nil},
		"a null member":         {`"status":null`, nil},
		"a taint":               {`"status":"tainted"`, workspace.ErrOutsideClaim},
		"legacy attributes":     {`"attributes_flat":{"id":"b1"}`, workspace.ErrOutsideClaim},
		"an unknown member":     {`"later_member":{"x":1}`, workspace.ErrOutsideClaim},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body, err := mergeMembers(t, deposedState(instanceObject("a0", ""), instanceObject("b0", "")),
				deposedState(instanceObject("a1", ""), withMember(t, "b0", tc.member)))
			if !errors.Is(err, tc.want) {
				t.Fatalf("merge = %v, want %v", err, tc.want)
			}

			if err != nil {
				return
			}

			if got, want := instanceOf(
				t,
				body,
				"b",
			), decodeObject(
				t,
				instanceObject("b0", ""),
			); !reflect.DeepEqual(
				got,
				want,
			) {
				t.Errorf("instance outside the claim = %v, want its stored form %v", got, want)
			}
		})
	}
}

// TestMergeStateUpload_MemberChangesBack proves that no taint stays with no error
// when a job uploads twice, the first upload adds the taint and the second one
// removes it. The second upload equals the base in that instance, so only the
// comparison of the current state with the base finds the difference.
func TestMergeStateUpload_MemberChangesBack(t *testing.T) {
	t.Parallel()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	ctx := t.Context()

	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	content := deposedState(instanceObject("a0", ""), instanceObject("b0", ""))
	if err := f.push(t, newState("l1", 1, content), content); err != nil {
		t.Fatalf("push base: %v", err)
	}

	base, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		t.Fatalf("current: %v", err)
	}

	if _, err = f.svc.Unlock(ctx, f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	registerClaim(t, f, "job-a", base.ID, "null_resource.a", "null_resource.b")

	if _, err = f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	upload := func(a, b, serial string) error {
		var in mergeInput

		in.job = "job-a"
		in.content = strings.Replace(deposedState(a, b), `"serial":1`, `"serial":`+serial, 1)
		_, uploadErr := mergeUpload(ctx, t, f, in)

		return uploadErr
	}

	if err = upload(withMember(t, "a0", `"status":"tainted"`), instanceObject("b0", ""), "2"); err != nil {
		t.Fatalf("first upload: %v", err)
	}

	err = upload(instanceObject("a0", ""), instanceObject("b1", ""), "3")
	if !errors.Is(err, workspace.ErrBaseSuperseded) {
		t.Fatalf("second upload = %v, want ErrBaseSuperseded", err)
	}
}

// mergeMembers stores base, uploads content under a claim of null_resource.a and
// returns the merged state.
func mergeMembers(t *testing.T, base, content string) (string, error) {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pushPairBase(t, f, base)

	var in mergeInput

	in.job = "job-a"
	in.content = strings.Replace(content, `"serial":1`, `"serial":2`, 1)

	sv, err := mergeUpload(t.Context(), t, f, in)
	if err != nil {
		return "", err
	}

	return readBody(t, f, sv), nil
}

// decodeObject decodes one instance object.
func decodeObject(t *testing.T, text string) map[string]any {
	t.Helper()

	var object map[string]any
	if err := json.Unmarshal([]byte(text), &object); err != nil {
		t.Fatalf("decode object: %v", err)
	}

	return object
}

// instanceOf returns the only object of the resource name in the state body.
func instanceOf(t *testing.T, body, name string) map[string]any {
	t.Helper()

	type resource struct {
		Name      string           `json:"name"`
		Instances []map[string]any `json:"instances"`
	}

	var doc struct {
		Resources []resource `json:"resources"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode state: %v", err)
	}

	for _, r := range doc.Resources {
		if r.Name == name && len(r.Instances) == 1 {
			return r.Instances[0]
		}
	}

	t.Fatalf("no single instance of %s in %s", name, body)

	return nil
}
