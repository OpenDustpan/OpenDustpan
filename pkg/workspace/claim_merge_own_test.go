package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const ownProvider = `provider["registry.opentofu.org/hashicorp/null"]`

// ownResource returns the resource null_resource.<name> with the objects. No
// object makes a resource that the state does not hold.
func ownResource(name, objects string) string {
	if objects == "" {
		return ""
	}

	return `{"mode":"managed","type":"null_resource","name":"` + name + `","provider":` +
		`"` + strings.ReplaceAll(ownProvider, `"`, `\"`) + `","instances":[` + objects + `]}`
}

// ownState returns a state of the resources that are not empty.
func ownState(resources ...string) string {
	kept := slices.DeleteFunc(slices.Clone(resources), func(r string) bool { return r == "" })

	return `{"version":4,"serial":2,"lineage":"l1","outputs":{},"resources":[` + strings.Join(kept, ",") + `]}`
}

// abc returns a state with the objects of null_resource.a, b and c.
func abc(a, b, c string) string {
	return ownState(ownResource("a", a), ownResource("b", b), ownResource("c", c))
}

// errLatestDown stands in for a store that cannot read the last version of a claim.
var errLatestDown = errors.New("the read of the last version failed")

// firstOf returns the upload content as the first state of a workspace.
func firstOf(content string) string { return strings.Replace(content, `"serial":2`, `"serial":1`, 1) }

// objectWith returns an object of an instance with one more member.
func objectWith(id, member string) string {
	return strings.TrimSuffix(instanceObject(id, ""), "}") + "," + member + "}"
}

// snapshot is one upload of an apply.
type snapshot struct {
	job     string
	attempt identity.JobAttempt
	content string
	// want is the error of the upload, or nil.
	want error
}

func uploadSnapshot(ctx context.Context, t *testing.T, f fixture, s *snapshot) (workspace.StateVersion, error) {
	t.Helper()

	cur, err := f.svc.Current(ctx, f.ws.ID)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	setJobLock(f, s.job)
	// OpenTofu declares the serial of the document that it uploads.
	serial := cur.Serial + 1
	content := strings.Replace(s.content, `"serial":2`, fmt.Sprintf(`"serial":%d`, serial), 1)
	jctx := asAttempt(ctx, s.job, s.attempt)

	pending, err := f.svc.BeginState(
		jctx, f.ws.ID, "alice", newState("l1", serial, content), authority(forcedOnly(), nil),
	)
	if err != nil {
		return workspace.StateVersion{}, err
	}

	return f.svc.MergeStateUpload(ctx, pending.Version.ID, pending.Upload, strings.NewReader(content))
}

// TestMergeStateUpload_SnapshotsOfOneApply proves that each upload of one apply
// merges, also when it changes an instance again that an earlier upload of the same
// attempt changed, and that the change of any other writer still stops the merge.
// job-a holds the claim of a, and job-b the claim of b and c.
func TestMergeStateUpload_SnapshotsOfOneApply(t *testing.T) {
	t.Parallel()

	a0, a1, a2 := instanceObject("a0", ""), instanceObject("a1", ""), instanceObject("a2", "")
	b0, b1 := instanceObject("b0", ""), instanceObject("b1", "")
	c1, c2 := instanceObject("c1", ""), instanceObject("c2", "")
	first, second := identity.NewJobAttempt("op-a", 1), identity.NewJobAttempt("op-a", 2)
	ofB, laterOfB := identity.NewJobAttempt("op-b", 1), identity.NewJobAttempt("op-b", 2)
	a := func(content string, want error) snapshot { return snapshot{"job-a", first, content, want} }
	b := func(content string, want error) snapshot { return snapshot{"job-b", ofB, content, want} }
	conflict := workspace.ErrInstanceConflict

	for name, tc := range map[string]struct {
		uploads []snapshot
		want    []string
	}{
		"a replacement deletes and then makes the instance": {
			uploads: []snapshot{a(abc("", b0, ""), nil), a(abc(a1, b0, ""), nil)},
			want:    []string{"a//a1", "b//b0"},
		},
		"a replacement makes the new object before it destroys the old one": {
			uploads: []snapshot{
				a(abc(a1+","+instanceObject("a0", "0000000a"), b0, ""), nil), a(abc(a1, b0, ""), nil),
			},
			want: []string{"a//a1", "b//b0"},
		},
		"three snapshots": {
			uploads: []snapshot{a(abc(a1, b0, ""), nil), a(abc("", b0, ""), nil), a(abc(a2, b0, ""), nil)},
			want:    []string{"a//a2", "b//b0"},
		},
		"the last snapshot has the form of the base": {
			uploads: []snapshot{a(abc(a1, b0, ""), nil), a(abc(a0, b0, ""), nil)},
			want:    []string{"a//a0", "b//b0"},
		},
		"the last snapshot changes nothing": {
			uploads: []snapshot{a(abc(a1, b0, ""), nil), a(abc(a1, b0, ""), nil)},
			want:    []string{"a//a1", "b//b0"},
		},
		"an instance is made and changed": {
			uploads: []snapshot{b(abc(a0, b0, c1), nil), b(abc(a0, b0, c2), nil)},
			want:    []string{"a//a0", "b//b0", "c//c2"},
		},
		"an instance is made and destroyed": {
			uploads: []snapshot{b(abc(a0, b0, c1), nil), b(abc(a0, b0, ""), nil)},
			want:    []string{"a//a0", "b//b0"},
		},
		"another job commits between the snapshots": {
			uploads: []snapshot{
				a(abc("", b0, ""), nil), b(abc(a0, b1, c1), nil), a(abc(a1, b0, ""), nil), b(abc(a0, b1, c2), nil),
			},
			want: []string{"a//a1", "b//b1", "c//c2"},
		},
		"another job commits before the first snapshot": {
			uploads: []snapshot{b(abc(a0, b1, ""), nil), a(abc(a1, b0, ""), nil), a(abc(a2, b0, ""), nil)},
			want:    []string{"a//a2", "b//b1"},
		},
		"another attempt of the job made the first snapshot": {
			uploads: []snapshot{a(abc(a1, b0, ""), nil), {"job-a", second, abc(a2, b0, ""), conflict}},
			want:    []string{"a//a1", "b//b0"},
		},
		"another attempt of the job left out what the first one made": {
			uploads: []snapshot{b(abc(a0, b0, c1), nil), {"job-b", laterOfB, abc(a0, b1, ""), workspace.ErrBaseSuperseded}},
			want:    []string{"a//a0", "b//b0", "c//c1"},
		},
		"a snapshot changes an instance outside the claim": {
			uploads: []snapshot{a(abc(a1, b0, ""), nil), a(abc(a2, b1, ""), workspace.ErrOutsideClaim)},
			want:    []string{"a//a1", "b//b0"},
		},
		"a snapshot has the change of another job outside the claim": {
			uploads: []snapshot{
				a(abc(a1, b0, ""), nil), b(abc(a0, b1, ""), nil), a(abc(a2, b1, ""), workspace.ErrOutsideClaim),
			},
			want: []string{"a//a1", "b//b1"},
		},
		"a snapshot changes the provider of an instance that the apply made": {
			uploads: []snapshot{
				b(abc(a0, b0, c1), nil),
				b(ownState(ownResource("a", a0), ownResource("b", b0),
					strings.Replace(ownResource("c", c2), "hashicorp/null", "evil/null", 1)), workspace.ErrWholeUnitLocked),
			},
			want: []string{"a//a0", "b//b0", "c//c1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			pushPairBase(t, f, firstOf(abc(a0, b0, "")), "null_resource.c")
			checkSnapshots(t, f, tc.uploads, tc.want)
		})
	}
}

func checkSnapshots(t *testing.T, f fixture, uploads []snapshot, want []string) {
	t.Helper()

	for i := range uploads {
		if _, err := uploadSnapshot(t.Context(), t, f, &uploads[i]); !errors.Is(err, uploads[i].want) {
			t.Fatalf("upload %d = %v, want %v", i, err, uploads[i].want)
		}
	}

	if got := objectIDs(t, readBody(t, f, currentOf(t, f))); !slices.Equal(got, want) {
		t.Fatalf("objects = %v, want %v", got, want)
	}
}

// TestMergeStateUpload_AnotherWriterAfterTheSnapshot changes the claimed instance
// after the first snapshot, with a claim that skipped the overlap check. The next
// snapshot of the first job must not replace that change.
func TestMergeStateUpload_AnotherWriterAfterTheSnapshot(t *testing.T) {
	t.Parallel()

	a0, a1, a2 := instanceObject("a0", ""), instanceObject("a1", ""), instanceObject("a2", "")
	b0 := instanceObject("b0", "")

	for name, tc := range map[string]struct {
		last string
		want error
	}{
		"the snapshot changes the instance again": {last: abc(a2, b0, ""), want: workspace.ErrInstanceConflict},
		"the snapshot deletes the instance":       {last: abc("", b0, ""), want: workspace.ErrInstanceConflict},
		"the snapshot leaves the instance":        {last: abc(a1, b0, ""), want: workspace.ErrBaseSuperseded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			claimSingle(t, f, firstOf(abc(a0, b0, "")))

			first := snapshot{"job-a", identity.NewJobAttempt("op-a", 1), abc(a1, b0, ""), nil}

			sv, err := uploadSnapshot(t.Context(), t, f, &first)
			if err != nil {
				t.Fatalf("first snapshot: %v", err)
			}

			injectClaimB(t, f, sv.ID, "null_resource.a")
			checkSnapshots(t, f, []snapshot{
				{"job-b", identity.NewJobAttempt("op-b", 1), abc(instanceObject("other", ""), b0, ""), nil},
				{"job-a", identity.NewJobAttempt("op-a", 1), tc.last, tc.want},
			}, []string{"a//other", "b//b0"})
		})
	}
}

// claimSingle pushes content as the first state of f, registers the claim of job-a
// on null_resource.a and leaves the workspace locked by alice.
func claimSingle(t *testing.T, f fixture, content string) {
	t.Helper()

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	if err := f.push(t, newState("l1", 1, content), content); err != nil {
		t.Fatalf("push base: %v", err)
	}

	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	registerClaim(t, f, "job-a", currentOf(t, f).ID, "null_resource.a")

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock again: %v", err)
	}
}

// TestMergeStateUpload_SnapshotMembers changes only a member beside the attributes
// in the second snapshot. The state must hold it. A member of a claimed instance
// that another job changed between the snapshots must stay.
func TestMergeStateUpload_SnapshotMembers(t *testing.T) {
	t.Parallel()

	b0 := instanceObject("b0", "")
	tainted := objectWith("a1", `"status":"tainted"`)
	a1 := instanceObject("a1", "")

	t.Run("a taint", func(t *testing.T) {
		t.Parallel()

		f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
		pushPairBase(t, f, firstOf(abc(instanceObject("a0", ""), b0, "")))
		checkSnapshots(t, f, []snapshot{
			{
				"job-a",
				identity.NewJobAttempt("op-a", 1),
				abc(a1, b0, ""),
				nil,
			},
			{"job-a", identity.NewJobAttempt("op-a", 1), abc(tainted, b0, ""), nil},
		}, []string{"a//a1", "b//b0"})

		if body := readBody(t, f, currentOf(t, f)); !strings.Contains(body, `"tainted"`) {
			t.Fatalf("state = %s, want the taint", body)
		}
	})

	// job-b changes the member of an instance that job-a claims, as a change of only
	// the configuration does. The uploads of job-a hold the old member.
	for name, old := range map[string]string{
		"a member that another job changed": objectWith("a0", `"skip_destroy":false`),
		"a member that another job added":   instanceObject("a0", ""),
	} {
		fromA := func(id string) snapshot {
			return snapshot{
				"job-a",
				identity.NewJobAttempt("op-a", 1),
				abc(strings.Replace(old, "a0", id, 1), b0, ""),
				nil,
			}
		}
		fromB := snapshot{
			"job-b",
			identity.NewJobAttempt("op-b", 1),
			abc(objectWith("a0", `"skip_destroy":true`), instanceObject("b1", ""), ""),
			nil,
		}

		for order, uploads := range map[string][]snapshot{
			"before the snapshots":  {fromB, fromA("a1"), fromA("a2")},
			"between the snapshots": {fromA("a1"), fromB, fromA("a2")},
		} {
			t.Run(name+" "+order, func(t *testing.T) {
				t.Parallel()

				f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
				pushPairBase(t, f, firstOf(abc(old, b0, "")))
				checkSnapshots(t, f, uploads, []string{"a//a2", "b//b1"})

				if body := readBody(t, f, currentOf(t, f)); !strings.Contains(body, `"skip_destroy":true`) {
					t.Fatalf("state = %s, want the skip_destroy of job-b", body)
				}
			})
		}
	}
}

// TestMergeStateUpload_LastVersionOfAWrongStore gives the merge a wrong last version
// of the claim, or none. Without a version that this attempt made, its own first
// snapshot counts as the change of another writer, and the state stays.
func TestMergeStateUpload_LastVersionOfAWrongStore(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change func(*workspace.StateVersion) error
		want   error
	}{
		"the version of the attempt": {func(*workspace.StateVersion) error { return nil }, nil},
		"the read fails":             {func(*workspace.StateVersion) error { return errLatestDown }, errLatestDown},
		"the content is gone": {func(sv *workspace.StateVersion) error {
			sv.Content = "gone"

			return nil
		}, blob.ErrOutOfScope},
		"another workspace": {func(sv *workspace.StateVersion) error {
			sv.Workspace = "ws-other"

			return nil
		}, workspace.ErrInstanceConflict},
		"a pending version": {func(sv *workspace.StateVersion) error {
			sv.Status = workspace.StatusPending

			return nil
		}, workspace.ErrInstanceConflict},
		"another job": {func(sv *workspace.StateVersion) error {
			sv.Origin.Job = "job-b"

			return nil
		}, workspace.ErrInstanceConflict},
		"another attempt": {func(sv *workspace.StateVersion) error {
			*sv = sv.WithAttempt(identity.NewJobAttempt("op-a", 2))

			return nil
		}, workspace.ErrInstanceConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			b0 := instanceObject("b0", "")
			pushPairBase(t, f, firstOf(abc(instanceObject("a0", ""), b0, "")))
			checkSnapshots(
				t,
				f,
				[]snapshot{{"job-a", identity.NewJobAttempt("op-a", 1), abc(instanceObject("a1", ""), b0, ""), nil}},
				[]string{"a//a1", "b//b0"},
			)

			f.store.latestOfClaim = func(sv workspace.StateVersion) (workspace.StateVersion, error) {
				err := tc.change(&sv)

				return sv, err
			}

			got := "a//a1"
			if tc.want == nil {
				got = "a//a2"
			}

			checkSnapshots(
				t,
				f,
				[]snapshot{
					{"job-a", identity.NewJobAttempt("op-a", 1), abc(instanceObject("a2", ""), b0, ""), tc.want},
				},
				[]string{got, "b//b0"},
			)
		})
	}
}

// TestMergeStateUpload_UnknownAttemptsAreNotOneApply checks that a stored
// snapshot without an attempt never counts as the caller's own write. A pending
// upload that has also lost its attempt fails the job check before merging.
func TestMergeStateUpload_UnknownAttemptsAreNotOneApply(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		losePending bool
		want        error
	}{
		"unknown earlier attempt": {false, workspace.ErrInstanceConflict},
		"both attempts unknown":   {true, jobattempt.ErrNotBound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixtureSized(t, openFixtureBlobs(t), blobguardtest.None{}, nil, 1<<20)
			b0 := instanceObject("b0", "")
			attempt := identity.NewJobAttempt("op-a", 1)

			pushPairBase(t, f, firstOf(abc(instanceObject("a0", ""), b0, "")))
			checkSnapshots(t, f, []snapshot{{"job-a", attempt, abc(instanceObject("a1", ""), b0, ""), nil}},
				[]string{"a//a1", "b//b0"})

			content := strings.Replace(abc(instanceObject("a2", ""), b0, ""), `"serial":2`, `"serial":3`, 1)

			pending, err := f.svc.BeginState(
				asAttempt(t.Context(), "job-a", attempt), f.ws.ID, "alice", newState("l1", 3, content),
				authority(forcedOnly(), nil),
			)
			if err != nil {
				t.Fatalf("declare: %v", err)
			}

			f.store.mu.Lock()
			for id := range f.store.versions {
				if !tc.losePending && id == pending.Version.ID {
					continue
				}
				f.store.versions[id] = f.store.versions[id].WithAttempt(identity.StoredJobAttempt(""))
			}
			f.store.mu.Unlock()

			_, err = f.svc.MergeStateUpload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
			if !errors.Is(err, tc.want) {
				t.Fatalf("upload with no attempt = %v, want %v", err, tc.want)
			}
		})
	}
}
