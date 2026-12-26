package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var errRemainingStore = errors.New("the store does not answer")

// remainingFake is the unit lookup and both state readers of one case.
type remainingFake struct {
	live       identity.Object
	unitErr    error
	deployment string
	stackErr   error
	count      int64
	countErr   error
	stack      stack.Ref
	workspace  workspace.ID
	// stackID is the ID of the stack that the read by name finds.
	stackID stack.ID
	// later is the unit that each lookup after the first one finds, when it is set.
	later   identity.Object
	lookups int
}

// noRemaining returns a fake with no unit and no answer.
func noRemaining() remainingFake {
	return remainingFake{
		live: identity.Object{}, unitErr: nil, deployment: "", stackErr: nil, count: 0, countErr: nil,
		stack: stack.Ref{Namespace: "", Project: "", Stack: ""}, workspace: "",
		stackID: "unt-1", later: identity.Object{}, lookups: 0,
	}
}

// workspaceAnswer returns a fake of the workspace unit whose count is n and err.
func workspaceAnswer(unit identity.Object, n int64, err error) remainingFake {
	f := noRemaining()
	f.live, f.count, f.countErr = unit, n, err

	return f
}

// stackAnswer returns a fake of the stack unit whose latest state is deployment and err.
func stackAnswer(unit identity.Object, deployment string, err error) remainingFake {
	f := noRemaining()
	f.live, f.deployment, f.stackErr = unit, deployment, err

	return f
}

// noUnitAnswer returns a fake whose lookup of the unit fails with err.
func noUnitAnswer(err error) remainingFake {
	f := noRemaining()
	f.unitErr = err

	return f
}

func (f *remainingFake) Unit(context.Context, identity.Object) (identity.Object, error) {
	return identity.Object{}, errRemainingStore
}

func (f *remainingFake) UnitByID(context.Context, namespace.Name, string) (identity.Object, error) {
	f.lookups++
	if f.lookups > 1 && f.later.UnitName() != "" {
		return f.later, f.unitErr
	}

	return f.live, f.unitErr
}

func (f *remainingFake) Export(_ context.Context, ref stack.Ref) (stack.Checkpoint, error) {
	f.stack = ref

	var cp stack.Checkpoint

	cp.Deployment, cp.StackID = []byte(f.deployment), f.stackID

	return cp, f.stackErr
}

func (f *remainingFake) RemainingResources(_ context.Context, id workspace.ID) (int64, error) {
	f.workspace = id

	return f.count, f.countErr
}

// remainingUnit returns the unit name of tool with a stable ID.
func remainingUnit(t *testing.T, tool, name string) identity.Object {
	t.Helper()

	u, err := identity.UnitObject(tool, "acme", name)
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	return u.WithUnitID("unt-1")
}

// TestUnitResources proves which answers of the readers are a count, which can never
// become one, and which the caller can try again. None of them gives 0 for a unit that
// the server did not count.
func TestUnitResources(t *testing.T) {
	t.Parallel()

	tofu, pulumi := remainingUnit(t, opentofuTool, "net"), remainingUnit(t, pulumiTool, "web/prod")

	tests := []struct {
		name string
		unit identity.Object
		fake remainingFake
		want int64
		err  error
	}{
		{"a workspace", tofu, workspaceAnswer(tofu, 2, nil), 2, nil},
		{"an empty workspace", tofu, workspaceAnswer(tofu, 0, nil), 0, nil},
		{
			"an encrypted state",
			tofu,
			workspaceAnswer(tofu, 0, workspace.ErrClientEncrypted),
			0,
			job.ErrStateNotCountable,
		},
		{"a damaged state", tofu, workspaceAnswer(tofu, 0, workspace.ErrInvalidState), 0, job.ErrStateNotCountable},
		{"a state over the limit", tofu, workspaceAnswer(tofu, 0, workspace.ErrTooLarge), 0, job.ErrStateNotCountable},
		{"a workspace store that fails", tofu, workspaceAnswer(tofu, 0, errRemainingStore), 0, errRemainingStore},
		{"a stack", pulumi, stackAnswer(pulumi, `{"resources":[{"type":"a:b:C"}]}`, nil), 1, nil},
		{"a stack with no state", pulumi, stackAnswer(pulumi, "", stack.ErrNoState), 0, nil},
		{
			"a create that did not finish",
			pulumi,
			stackAnswer(pulumi, `{"pending_operations":[{"type":"creating"}]}`, nil),
			0,
			job.ErrCreateNotFinished,
		},
		{
			"a workspace blob that differs", tofu, workspaceAnswer(tofu, 0, workspace.ErrStoredContentMismatch), 0,
			job.ErrStateNotCountable,
		},
		{
			"a sealed state that does not open", tofu, workspaceAnswer(tofu, 0, workspace.ErrSealedContent), 0,
			job.ErrStateNotCountable,
		},
		{"a workspace that is gone", tofu, workspaceAnswer(tofu, 0, workspace.ErrNotFound), 0, workspace.ErrNotFound},
		{"a damaged deployment", pulumi, stackAnswer(pulumi, "{", nil), 0, job.ErrStateNotCountable},
		{
			"a checkpoint that differs",
			pulumi,
			stackAnswer(pulumi, "", stack.ErrCheckpointMismatch),
			0,
			job.ErrStateNotCountable,
		},
		{
			"a checkpoint over the limit",
			pulumi,
			stackAnswer(pulumi, "", stack.ErrTooLarge),
			0,
			job.ErrStateNotCountable,
		},
		{
			"a blob store that fails",
			pulumi,
			stackAnswer(pulumi, "", stack.ErrCheckpointUnavailable),
			0,
			stack.ErrCheckpointUnavailable,
		},
		{"a unit that is gone", tofu, noUnitAnswer(job.ErrNotFound), 0, job.ErrStateNotCountable},
		{"a lookup that fails", tofu, noUnitAnswer(errRemainingStore), 0, errRemainingStore},
		{
			"an ID of a unit of another tool",
			tofu,
			stackAnswer(pulumi, "", stack.ErrNoState),
			0,
			job.ErrStateNotCountable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := tc.fake

			got, err := unitResources{units: &fake, stacks: &fake, workspaces: &fake}.Remaining(t.Context(), tc.unit)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("Remaining = %d, %v; want %d, %v", got, err, tc.want, tc.err)
			}

			if errors.Is(err, errRemainingStore) && errors.Is(err, job.ErrStateNotCountable) {
				t.Fatalf("Remaining = %v; a store that fails must allow a new try", err)
			}
		})
	}
}

// TestUnitResourcesOfAnEncryptedState proves that only a state that the client encrypted
// lets the claimer use the count of the runner, and that the error names the state.
func TestUnitResourcesOfAnEncryptedState(t *testing.T) {
	t.Parallel()

	unit := remainingUnit(t, opentofuTool, "net")

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"an encrypted state":       {&workspace.EncryptedStateError{Name: "the name"}, "the name"},
		"an encrypted state alone": {workspace.ErrClientEncrypted, ""},
		"a damaged state":          {workspace.ErrInvalidState, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fake := workspaceAnswer(unit, 0, tc.err)
			_, err := unitResources{units: &fake, stacks: &fake, workspaces: &fake}.Remaining(t.Context(), unit)

			encrypted, ok := errors.AsType[*job.EncryptedStateError](err)
			if !errors.Is(err, job.ErrStateNotCountable) || ok != (tc.want != "") || ok && encrypted.State != tc.want {
				t.Fatalf("Remaining = %v; want the encrypted state %q", err, tc.want)
			}
		})
	}
}

// TestUnitResourcesRenamed proves that the count reads the unit by its stable ID, so a
// rename while the job runs does not read the state of the old name.
func TestUnitResourcesRenamed(t *testing.T) {
	t.Parallel()

	fake := stackAnswer(remainingUnit(t, pulumiTool, "web/new"), "", stack.ErrNoState)

	_, err := unitResources{units: &fake, stacks: &fake, workspaces: &fake}.
		Remaining(t.Context(), remainingUnit(t, pulumiTool, "web/old"))
	if err != nil || fake.stack.String() != "acme/web/new" {
		t.Fatalf("Remaining read the stack %s, %v; want acme/web/new", fake.stack, err)
	}
}

// TestUnitResourcesRenamedDuringTheCount proves that a rename between the lookup and the
// read by name never gives the count of another stack.
func TestUnitResourcesRenamedDuringTheCount(t *testing.T) {
	t.Parallel()

	unit := remainingUnit(t, pulumiTool, "web/old")

	other := stackAnswer(unit, `{"resources":[]}`, nil)
	other.stackID = "unt-2"

	running := stackAnswer(unit, `{"resources":[{"type":"a:b:C"}]}`, nil)
	running.stackID = ""

	n, err := unitResources{units: &running, stacks: &running, workspaces: &running}.Remaining(t.Context(), unit)
	if n != 1 || err != nil {
		t.Fatalf("Remaining of an update that runs = %d, %v; want 1", n, err)
	}

	renamed := running
	renamed.lookups, renamed.later = 0, remainingUnit(t, pulumiTool, "web/new")

	none := stackAnswer(unit, "", stack.ErrNoState)
	none.later = remainingUnit(t, pulumiTool, "web/new")

	for name, fake := range map[string]*remainingFake{"a new stack has the name": &other, "no stack state": &none, "an update that runs": &renamed} {
		_, err := unitResources{units: fake, stacks: fake, workspaces: fake}.Remaining(t.Context(), unit)
		if !errors.Is(err, errUnitRenamed) {
			t.Fatalf("%s: Remaining = %v; want %v", name, err, errUnitRenamed)
		}
	}
}

// TestWireRemainingResourcesNeedsReaders proves that a server with no reader of the
// state of a tool does not start its runner jobs.
func TestWireRemainingResourcesNeedsReaders(t *testing.T) {
	t.Parallel()

	var (
		cfg settings
		svc services
	)

	err := wireRemainingResources(&cfg, svc, job.NewClaimer(nil, nil, nil, nil))
	if !errors.Is(err, errNoRemainingResources) {
		t.Fatalf("wireRemainingResources = %v; want %v", err, errNoRemainingResources)
	}
}
