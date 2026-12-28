package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	stateHead      = `{"version":4,"serial":1,"lineage":"l1","outputs":{},"resources":[`
	stateOfNothing = stateHead + `]}`
	stateOfOne     = stateHead + `{"mode":"managed","type":"t","name":"n","instances":[{"attributes":{"id":"i-1"}}]}]}`
	stateOfNoMode  = stateHead + `{"mode":"other","type":"t","name":"n","instances":[]}]}`
)

// TestNewCheckedState checks which results of a count a caller can make.
func TestNewCheckedState(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		id      workspace.ID
		current workspace.StateVersionID
		count   workspace.ResourceCount
		want    error
	}{
		"no state version": {"ws-1", "", workspace.ResourcesNone, nil},
		"no resources":     {"ws-1", "sv-1", workspace.ResourcesNone, nil},
		"resources":        {"ws-1", "sv-1", workspace.ResourcesSome, nil},
		"not readable":     {"ws-1", "sv-1", workspace.ResourcesNotReadable, nil},
		"no workspace":     {"", "sv-1", workspace.ResourcesNone, workspace.ErrInvalid},
		"no count":         {"ws-1", "sv-1", 0, workspace.ErrInvalid},
		"unknown count":    {"ws-1", "sv-1", workspace.ResourcesSome + 1, workspace.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checked, err := workspace.NewCheckedState(tc.id, tc.current, tc.count)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if got := checked.Count(); got != tc.count {
				t.Errorf("count = %d, want %d", got, tc.count)
			}

			if got, want := checked.NeedsOverride(), tc.count != workspace.ResourcesNone; got != want {
				t.Errorf("needs the override = %t, want %t", got, want)
			}
		})
	}

	if !(workspace.CheckedState{}).NeedsOverride() {
		t.Error("the zero value needs no override, want one")
	}
}

// deleteFixture returns a fixture whose workspace holds content, and is not
// locked. An empty content gives a workspace with no state.
func deleteFixture(t *testing.T, content string) fixture {
	t.Helper()

	f := newSealedFixture(t)
	if content == "" {
		return f
	}

	uploadSealedState(t, f, content, "x")

	if _, err := f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	return f
}

// removeStateBlobs deletes the content of the state of the fixture workspace.
func removeStateBlobs(t *testing.T, f fixture) {
	t.Helper()

	for _, obj := range listStateBlobs(t, f.blobs, f.ws.ID) {
		if err := f.blobs.Delete(t.Context(), obj.Key); err != nil {
			t.Fatalf("delete %s: %v", obj.Key, err)
		}
	}
}

// tamperStateBlobs replaces the sealed content of the state of the fixture
// workspace.
func tamperStateBlobs(t *testing.T, f fixture) {
	t.Helper()

	objs := listStateBlobs(t, f.blobs, f.ws.ID)
	removeStateBlobs(t, f)

	for _, obj := range objs {
		if err := f.blobs.Put(t.Context(), obj.Key, strings.NewReader("no sealed content")); err != nil {
			t.Fatalf("write %s: %v", obj.Key, err)
		}
	}
}

// changeStateDigest makes the recorded MD5 of the current state wrong.
func changeStateDigest(_ *testing.T, f fixture) {
	id := f.store.current[f.ws.ID]
	sv := f.store.versions[id]
	sv.MD5[0] ^= 0xff
	f.store.versions[id] = sv
}

// damageStateOutputs replaces the sealed outputs of the current state. The content
// stays good.
func damageStateOutputs(f fixture) {
	id := f.store.current[f.ws.ID]
	sv := f.store.versions[id]
	sv.Outputs = []byte("no sealed outputs")
	f.store.versions[id] = sv
}

// deleteAs returns the audit entry of a delete with action.
func deleteAs(action string) audit.Entry {
	e := retentionEntry()
	e.Action = action

	return e
}

// requireLive fails unless the workspace of the fixture exists.
func requireLive(t *testing.T, f fixture) {
	t.Helper()

	if _, err := f.svc.Get(t.Context(), f.ws.Ref); err != nil {
		t.Fatalf("get the workspace: %v, want it to stay", err)
	}
}

// requireOutcome fails unless a refused delete kept the workspace, and an accepted
// one, with a nil refusal, deleted it.
func requireOutcome(t *testing.T, f fixture, refusal error) {
	t.Helper()

	if refusal != nil {
		requireLive(t, f)

		return
	}

	if _, err := f.svc.Get(t.Context(), f.ws.Ref); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("get the workspace: %v, want ErrNotFound", err)
	}
}

// TestSafeDeleteRefusesResources asks for a safe delete as each caller, also one
// whose entry names the override. A workspace with resources, or with a state
// that the server cannot read, stays. The store of the test does not check the
// count, so the refusal comes from the service.
func TestSafeDeleteRefusesResources(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		state  string
		damage func(*testing.T, fixture)
		want   error
	}{
		"no state":              {"", nil, nil},
		"no resources":          {stateOfNothing, nil, nil},
		"resources":             {stateOfOne, nil, workspace.ErrHasResources},
		"unknown resource mode": {stateOfNoMode, nil, workspace.ErrStateNotReadable},
		"content is gone":       {stateOfNothing, removeStateBlobs, workspace.ErrStateNotReadable},
		"content is replaced":   {stateOfNothing, tamperStateBlobs, workspace.ErrStateNotReadable},
		"content has another digest": {
			stateOfNothing, changeStateDigest, workspace.ErrStateNotReadable,
		},
	} {
		for _, action := range []string{"unit:manage", string(identity.ActionUnitDeleteForced)} {
			t.Run(name+" as "+action, func(t *testing.T) {
				t.Parallel()

				f := deleteFixture(t, tc.state)
				f.store.trusting = true

				if tc.damage != nil {
					tc.damage(t, f)
				}

				if err := f.svc.SafeDelete(t.Context(), f.ws.Ref, deleteAs(action)); !errors.Is(err, tc.want) {
					t.Fatalf("safe delete = %v, want %v", err, tc.want)
				}

				requireOutcome(t, f, tc.want)
			})
		}
	}
}

// TestForceDeleteNeedsTheOverride asks for a forced delete with hostile entries
// and counts. Only the exact action deletes a workspace with resources, and a
// caller that says "none" does not change that. The store of the test does not
// check the count, so the refusal comes from the service.
func TestForceDeleteNeedsTheOverride(t *testing.T) {
	t.Parallel()

	const forced = string(identity.ActionUnitDeleteForced)

	for name, tc := range map[string]struct {
		state  string
		action string
		forged workspace.ResourceCount
		want   error
	}{
		"resources with the override":        {stateOfOne, forced, 0, nil},
		"not readable with the override":     {stateOfNoMode, forced, 0, nil},
		"no resources with unit:manage":      {stateOfNothing, "unit:manage", 0, nil},
		"no state with unit:manage":          {"", "unit:manage", 0, nil},
		"resources with unit:manage":         {stateOfOne, "unit:manage", 0, workspace.ErrDeleteOverride},
		"not readable with unit:manage":      {stateOfNoMode, "unit:manage", 0, workspace.ErrDeleteOverride},
		"resources with no action":           {stateOfOne, "", 0, workspace.ErrDeleteOverride},
		"action in another case":             {stateOfOne, "Unit:Delete-Forced", 0, workspace.ErrDeleteOverride},
		"action with a space":                {stateOfOne, forced + " ", 0, workspace.ErrDeleteOverride},
		"forged count of none":               {stateOfOne, "unit:manage", workspace.ResourcesNone, workspace.ErrDeleteOverride},
		"forged count of a state not read":   {stateOfNoMode, "unit:manage", workspace.ResourcesNone, workspace.ErrDeleteOverride},
		"count of some for an empty state":   {stateOfNothing, "unit:manage", workspace.ResourcesSome, workspace.ErrDeleteOverride},
		"forged count of none, no authority": {stateOfOne, "", workspace.ResourcesNone, workspace.ErrDeleteOverride},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := deleteFixture(t, tc.state)
			f.store.trusting = true

			checked, err := f.svc.CheckState(t.Context(), f.ws.Ref)
			if err != nil {
				t.Fatalf("check the state: %v", err)
			}

			if tc.forged != 0 {
				checked, err = workspace.NewCheckedState(f.ws.ID, f.store.current[f.ws.ID], tc.forged)
				if err != nil {
					t.Fatalf("forge a count: %v", err)
				}
			}

			if err := f.svc.ForceDelete(t.Context(), f.ws.Ref, checked, deleteAs(tc.action)); !errors.Is(err, tc.want) {
				t.Fatalf("forced delete = %v, want %v", err, tc.want)
			}

			requireOutcome(t, f, tc.want)
		})
	}
}

// TestForceDeleteOfADamagedState deletes a workspace whose content is missing or
// damaged. That is a state that the server cannot read, not an error: the exact
// action deletes the workspace, and unit:manage does not.
func TestForceDeleteOfADamagedState(t *testing.T) {
	t.Parallel()

	for name, damage := range map[string]func(*testing.T, fixture){
		"gone": removeStateBlobs, "replaced": tamperStateBlobs, "another digest": changeStateDigest,
	} {
		for action, want := range map[string]error{
			"unit:manage": workspace.ErrDeleteOverride, string(identity.ActionUnitDeleteForced): nil,
		} {
			t.Run(name+" as "+action, func(t *testing.T) {
				t.Parallel()

				f := deleteFixture(t, stateOfNothing)
				damage(t, f)

				checked, err := f.svc.CheckState(t.Context(), f.ws.Ref)
				if err != nil || checked.Count() != workspace.ResourcesNotReadable {
					t.Fatalf("check the state = %d, %v, want not readable", checked.Count(), err)
				}

				if err := f.svc.ForceDelete(t.Context(), f.ws.Ref, checked, deleteAs(action)); !errors.Is(err, want) {
					t.Fatalf("forced delete = %v, want %v", err, want)
				}

				requireOutcome(t, f, want)
			})
		}
	}
}

// TestStateSizeOpensNothing reads the size of a state whose outputs and content are
// damaged. A size that needs them would stop the delete of such a workspace, also
// for a caller with the override.
func TestStateSizeOpensNothing(t *testing.T) {
	t.Parallel()

	f := deleteFixture(t, stateOfNothing)
	damageStateOutputs(f)

	if _, err := f.svc.Current(t.Context(), f.ws.ID); !errors.Is(err, workspace.ErrSealedContent) {
		t.Fatalf("read the damaged state = %v, want ErrSealedContent", err)
	}

	removeStateBlobs(t, f)

	size, err := f.svc.StateSize(t.Context(), f.ws.Ref)
	if err != nil || size != int64(len(stateOfNothing)) {
		t.Fatalf("size = %d, %v, want %d", size, err, len(stateOfNothing))
	}

	empty := deleteFixture(t, "")
	if size, err := empty.svc.StateSize(t.Context(), empty.ws.Ref); err != nil || size != 0 {
		t.Errorf("size with no state = %d, %v, want 0", size, err)
	}

	missing := workspace.Ref{Namespace: "acme", Name: "ghost"}
	if _, err := empty.svc.StateSize(t.Context(), missing); !errors.Is(err, workspace.ErrNotFound) {
		t.Errorf("size of a missing workspace = %v, want ErrNotFound", err)
	}
}

// errCurrentFailed is the error of a store that does not answer.
var errCurrentFailed = errors.New("read the current state version: boom")

// TestDeleteStopsWhenTheStoreDoesNotAnswer reads the size and the count from a store
// that fails. Neither may look like a workspace with no state.
func TestDeleteStopsWhenTheStoreDoesNotAnswer(t *testing.T) {
	t.Parallel()

	f := deleteFixture(t, stateOfOne)
	f.store.trusting = true
	f.store.failCurrent = errCurrentFailed

	if _, err := f.svc.StateSize(t.Context(), f.ws.Ref); !errors.Is(err, errCurrentFailed) {
		t.Errorf("size = %v, want the error of the store", err)
	}

	if _, err := f.svc.CheckState(t.Context(), f.ws.Ref); !errors.Is(err, errCurrentFailed) {
		t.Errorf("check the state = %v, want the error of the store", err)
	}

	entry := deleteAs(string(identity.ActionUnitDeleteForced))
	if err := f.svc.SafeDelete(t.Context(), f.ws.Ref, entry); !errors.Is(err, errCurrentFailed) {
		t.Errorf("safe delete = %v, want the error of the store", err)
	}

	requireLive(t, f)
}

// TestDeleteNeverCountsTheStateOfAnotherWorkspace has a store that answers the
// empty state of another workspace for a workspace with resources.
func TestDeleteNeverCountsTheStateOfAnotherWorkspace(t *testing.T) {
	t.Parallel()

	f := deleteFixture(t, stateOfOne)
	f.store.trusting = true

	other, err := f.svc.Create(t.Context(), workspace.Ref{Namespace: "acme", Name: "other"}, memPlacement("acme"))
	if err != nil {
		t.Fatalf("create the other workspace: %v", err)
	}

	second := f
	second.ws = other
	f.store.current[f.ws.ID] = uploadSealedState(t, second, stateOfNothing, "x").ID

	err = f.svc.SafeDelete(t.Context(), f.ws.Ref, deleteAs("unit:manage"))
	if !errors.Is(err, workspace.ErrStateVersionNotFound) {
		t.Fatalf("safe delete = %v, want ErrStateVersionNotFound", err)
	}

	requireLive(t, f)
}

// TestForceDeleteRefusesAnotherState gives the count of another workspace, of an
// older state, and no count at all.
func TestForceDeleteRefusesAnotherState(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		id      workspace.ID
		current workspace.StateVersionID
		want    error
	}{
		"no count":          {"", "", workspace.ErrInvalid},
		"another workspace": {"ws-other", "", workspace.ErrStateChanged},
		"an older state":    {"this", "sv-old", workspace.ErrStateChanged},
		"before the state":  {"this", "", workspace.ErrStateChanged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := deleteFixture(t, stateOfOne)
			if tc.id == "this" {
				tc.id = f.ws.ID
			}

			// An invalid result is the zero value of a caller that ignores the error.
			checked, err := workspace.NewCheckedState(tc.id, tc.current, workspace.ResourcesNone)
			if (err != nil) != errors.Is(tc.want, workspace.ErrInvalid) {
				t.Fatalf("new checked state: %v", err)
			}

			entry := deleteAs(string(identity.ActionUnitDeleteForced))
			if err := f.svc.ForceDelete(t.Context(), f.ws.Ref, checked, entry); !errors.Is(err, tc.want) {
				t.Fatalf("forced delete = %v, want %v", err, tc.want)
			}

			requireLive(t, f)
		})
	}
}

// TestForceDeleteNamesARaceBeforeThePermission deletes as unit:manage. The first
// count does not describe the current state. The answer must be ErrStateChanged and
// not ErrDeleteOverride: the caller may have the permission and must count again.
// The store of the test does not check the count.
func TestForceDeleteNamesARaceBeforeThePermission(t *testing.T) {
	t.Parallel()

	for name, count := range map[string]workspace.ResourceCount{
		"no resources before": workspace.ResourcesNone,
		"resources before":    workspace.ResourcesSome,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := deleteFixture(t, "")
			f.store.trusting = true

			// Each count differs in one part only: the workspace has no state.
			for id, current := range map[workspace.ID]workspace.StateVersionID{f.ws.ID: "sv-old", "ws-other": ""} {
				checked, err := workspace.NewCheckedState(id, current, count)
				if err != nil {
					t.Fatalf("new checked state: %v", err)
				}

				err = f.svc.ForceDelete(t.Context(), f.ws.Ref, checked, deleteAs("unit:manage"))
				if !errors.Is(err, workspace.ErrStateChanged) || errors.Is(err, workspace.ErrDeleteOverride) {
					t.Errorf("forced delete with the count of %s = %v, want ErrStateChanged only", id, err)
				}
			}

			requireLive(t, f)
		})
	}
}

// TestForceDeleteStopsAtAStateThatLandsBetweenTheCounts counts an empty workspace,
// and then a state with resources lands. A delete with unit:manage must answer
// ErrStateChanged.
func TestForceDeleteStopsAtAStateThatLandsBetweenTheCounts(t *testing.T) {
	t.Parallel()

	f := newSealedFixture(t)
	f.store.trusting = true

	checked, err := f.svc.CheckState(t.Context(), f.ws.Ref)
	if err != nil {
		t.Fatalf("count the resources: %v", err)
	}

	uploadSealedState(t, f, stateOfOne, "x")

	if _, err = f.svc.Unlock(t.Context(), f.ws.ID, "alice"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	err = f.svc.ForceDelete(t.Context(), f.ws.Ref, checked, deleteAs("unit:manage"))
	if !errors.Is(err, workspace.ErrStateChanged) || errors.Is(err, workspace.ErrDeleteOverride) {
		t.Fatalf("forced delete = %v, want ErrStateChanged only", err)
	}

	requireLive(t, f)
}

// TestDeleteRefusesNoCount gives the zero value of a caller that ignores an
// error, with the action of the override. The service refuses it with no help
// from the store.
func TestDeleteRefusesNoCount(t *testing.T) {
	t.Parallel()

	f := deleteFixture(t, stateOfNothing)
	f.store.trusting = true

	entry := deleteAs(string(identity.ActionUnitDeleteForced))

	err := f.svc.ForceDelete(t.Context(), f.ws.Ref, workspace.CheckedState{}, entry)
	if !errors.Is(err, workspace.ErrInvalid) {
		t.Fatalf("forced delete = %v, want ErrInvalid", err)
	}

	requireLive(t, f)
}

// TestCheckStateFailsWhenTheStoreFails ends the request before the read. The
// result must be an error, not "not readable".
func TestCheckStateFailsWhenTheStoreFails(t *testing.T) {
	t.Parallel()

	f := deleteFixture(t, stateOfOne)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if checked, err := f.svc.CheckState(ctx, f.ws.Ref); err == nil {
		t.Fatalf("check the state = %+v, want an error", checked)
	}
}
