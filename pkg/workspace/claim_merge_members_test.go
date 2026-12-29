package workspace_test

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/identity"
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
		"skip destroy":          {instanceObject("a0", ""), withMember(t, "a0", `"skip_destroy":true`)},
		"identity":              {instanceObject("a0", ""), withMember(t, "a0", `"identity":{"id":"a0"}`)},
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

// TestMergeStateUpload_UnclaimedInstanceMembers proves what a merge does with an
// instance outside the claim that differs in one member. It keeps the stored form
// of a member that OpenTofu refreshes, takes a member that comes from the
// configuration, and refuses the upload for each other member. A difference that
// the merge dropped with no error would be a silent loss.
func TestMergeStateUpload_UnclaimedInstanceMembers(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		member string
		taken  bool
		want   error
	}{
		"private data":            {`"private":"new"`, false, nil},
		"schema version":          {`"schema_version":1`, false, nil},
		"identity":                {`"identity":{"id":"b0"}`, false, nil},
		"identity schema version": {`"identity_schema_version":1`, false, nil},
		"sensitive paths":         {`"sensitive_attributes":[[{"type":"get_attr","value":"id"}]]`, false, nil},
		"a null member":           {`"status":null`, false, nil},
		"dependencies":            {`"dependencies":["null_resource.a"]`, true, nil},
		"create before destroy":   {`"create_before_destroy":true`, true, nil},
		"skip destroy":            {`"skip_destroy":true`, true, nil},
		"a taint":                 {`"status":"tainted"`, false, workspace.ErrOutsideClaim},
		"legacy attributes":       {`"attributes_flat":{"id":"b1"}`, false, workspace.ErrOutsideClaim},
		"an unknown member":       {`"later_member":{"x":1}`, false, workspace.ErrOutsideClaim},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stored, uploaded := instanceObject("b0", ""), withMember(t, "b0", tc.member)

			body, err := mergeMembers(t, deposedState(instanceObject("a0", ""), stored),
				deposedState(instanceObject("a1", ""), uploaded))
			if !errors.Is(err, tc.want) {
				t.Fatalf("merge = %v, want %v", err, tc.want)
			}

			if err != nil {
				return
			}

			want := decodeObject(t, stored)
			if tc.taken {
				want = decodeObject(t, uploaded)
			}

			if got := instanceOf(t, body, "b"); !reflect.DeepEqual(got, want) {
				t.Errorf("instance outside the claim = %v, want %v", got, want)
			}
		})
	}
}

// TestMergeStateUpload_RemovedConfiguredMember proves that a merge removes a
// configured member that the upload no longer holds.
func TestMergeStateUpload_RemovedConfiguredMember(t *testing.T) {
	t.Parallel()

	body, err := mergeMembers(t,
		deposedState(instanceObject("a0", ""), withMember(t, "b0", `"skip_destroy":true`)),
		deposedState(instanceObject("a1", ""), instanceObject("b0", "")))
	if err != nil {
		t.Fatalf("merge = %v", err)
	}

	if got, want := instanceOf(t, body, "b"), decodeObject(t, instanceObject("b0", "")); !reflect.DeepEqual(got, want) {
		t.Errorf("instance outside the claim = %v, want %v", got, want)
	}
}

// TestMergeStateUpload_TwoJobsWriteMembers proves that the configured members that
// one job writes on the instance of another job never refuse the upload of that
// job. A member that the later job changed takes its form, and a member that the
// later job left alone keeps the form of the first job.
func TestMergeStateUpload_TwoJobsWriteMembers(t *testing.T) {
	t.Parallel()

	flaggedB := withMember(t, "b0", `"skip_destroy":true,"dependencies":["null_resource.a"]`)
	flaggedA := withMember(t, "a0", `"skip_destroy":true`)
	body := uploadPair(t,
		mergeInput{job: "job-a", content: deposedState(instanceObject("a1", ""), flaggedB), serial: 0},
		mergeInput{
			job:     "job-b",
			content: deposedState(flaggedA, withMember(t, "b1", `"dependencies":["null_resource.c"]`)),
			serial:  0,
		})

	for name, want := range map[string]string{
		"a": withMember(t, "a1", `"skip_destroy":true`),
		"b": withMember(t, "b1", `"skip_destroy":true,"dependencies":["null_resource.c"]`),
	} {
		if got := instanceOf(t, body, name); !reflect.DeepEqual(got, decodeObject(t, want)) {
			t.Errorf("instance %s = %v, want %s", name, got, want)
		}
	}
}

// TestMergeStateUpload_UnchangedClaimAfterMember proves that a job can upload with
// no change to one of its claimed instances after another job wrote a configured
// member on that instance. The member stays.
func TestMergeStateUpload_UnchangedClaimAfterMember(t *testing.T) {
	t.Parallel()

	state := func(a, b, c, serial string) string {
		third := strings.Replace(deposedState(c, b), `"name":"a"`, `"name":"c"`, 1)
		third = third[strings.Index(third, `"resources":[`)+len(`"resources":[`) : strings.Index(third, `,{"mode":"managed"`)]

		return strings.Replace(strings.TrimSuffix(deposedState(a, b), `]}`)+`,`+third+`]}`,
			`"serial":1`, `"serial":`+serial, 1)
	}

	a, b, c := instanceObject("a0", ""), instanceObject("b0", ""), instanceObject("c0", "")
	flagged := withMember(t, "b0", `"skip_destroy":true`)

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pushPairBase(t, f, state(a, b, c, "1"), "null_resource.c")

	for _, step := range []struct{ job, content string }{
		{"job-a", state(instanceObject("a1", ""), flagged, c, "2")},
		{"job-b", state(a, b, instanceObject("c1", ""), "3")},
	} {
		var in mergeInput

		in.job, in.content = step.job, step.content

		sv, err := mergeUpload(t.Context(), t, f, in)
		if err != nil {
			t.Fatalf("upload of %s: %v", step.job, err)
		}

		if got := instanceOf(t, readBody(t, f, sv), "b"); !reflect.DeepEqual(got, decodeObject(t, flagged)) {
			t.Errorf("instance after %s = %v, want %s", step.job, got, flagged)
		}
	}
}

// TestMergeStateUpload_RemovedInstanceStaysRemoved proves that a new configured
// member of an instance does not bring back an instance that another job removed.
func TestMergeStateUpload_RemovedInstanceStaysRemoved(t *testing.T) {
	t.Parallel()

	onlyA := deposedState(instanceObject("a0", ""), instanceObject("b0", ""))
	onlyA = onlyA[:strings.LastIndex(onlyA, `,{"mode":"managed"`)] + `]}`

	body := uploadPair(t,
		mergeInput{job: "job-b", content: onlyA, serial: 0},
		mergeInput{
			job:     "job-a",
			content: deposedState(instanceObject("a1", ""), withMember(t, "b0", `"skip_destroy":true`)),
			serial:  0,
		})
	if strings.Contains(body, `"b0"`) {
		t.Errorf("state = %s, want no instance of b", body)
	}
}

// TestMergeStateUpload_SecondUploadWithNewPrivateData proves that a job can upload
// again when only the private data of its claimed instance differs. The state takes
// the private data of the second upload.
func TestMergeStateUpload_SecondUploadWithNewPrivateData(t *testing.T) {
	t.Parallel()

	second := withMember(t, "a1", `"private":"new"`)

	body := uploadPair(t,
		mergeInput{job: "job-a", content: deposedState(instanceObject("a1", ""), instanceObject("b0", "")), serial: 0},
		mergeInput{job: "job-a", content: deposedState(second, instanceObject("b0", "")), serial: 0})
	if got := instanceOf(t, body, "a"); !reflect.DeepEqual(got, decodeObject(t, second)) {
		t.Errorf("claimed instance = %v, want %s", got, second)
	}
}

// uploadPair stores a base with one instance of null_resource.a and one of
// null_resource.b, uploads first and then second, and returns the last state.
func uploadPair(t *testing.T, first, second mergeInput) string {
	t.Helper()

	f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
	pushPairBase(t, f, deposedState(instanceObject("a0", ""), instanceObject("b0", "")))

	body := ""

	for i, in := range []mergeInput{first, second} {
		in.content = strings.Replace(in.content, `"serial":1`, `"serial":`+strconv.Itoa(i+2), 1)

		sv, err := mergeUpload(t.Context(), t, f, in)
		if err != nil {
			t.Fatalf("upload %d of %s: %v", i+1, in.job, err)
		}

		body = readBody(t, f, sv)
	}

	return body
}

// TestMergeStateUpload_MemberChangesBack proves that no taint stays with no error
// when two attempts of a job upload, the first one adds the taint and the second one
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

	upload := func(attempt int64, a, b, serial string) error {
		var in mergeInput

		in.job = "job-a"
		in.content = strings.Replace(deposedState(a, b), `"serial":1`, `"serial":`+serial, 1)
		_, uploadErr := mergeUpload(asAttempt(ctx, in.job, identity.NewJobAttempt("op-a", attempt)), t, f, in)

		return uploadErr
	}

	if err = upload(1, withMember(t, "a0", `"status":"tainted"`), instanceObject("b0", ""), "2"); err != nil {
		t.Fatalf("first upload: %v", err)
	}

	err = upload(2, instanceObject("a0", ""), instanceObject("b1", ""), "3")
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
