package workspace_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestReadWriteChange proves that the change of a write comes from the
// current state and the written state: the count of resources in the written
// state, and the addresses that only the current state holds. A workspace
// with no state gives the empty current version and no removal.
func TestReadWriteChange(t *testing.T) {
	t.Parallel()

	f := newRollbackFixture(t)

	got, err := f.svc.ReadWriteChange(t.Context(), f.ws.ID, []byte(stateAB))
	if err != nil {
		t.Fatalf("ReadWriteChange(no state) = %v", err)
	}

	if got.Current != "" || got.Resources != 2 || len(got.Removed) != 0 || got.Encrypted {
		t.Fatalf("change of the first state = %+v, want no current version, 2 resources, none removed", got)
	}

	versions := pushStates(t, f, stateAB)

	got, err = f.svc.ReadWriteChange(t.Context(), f.ws.ID, []byte(stateA))
	if err != nil {
		t.Fatalf("ReadWriteChange() = %v", err)
	}

	if got.Current != versions[0].ID || got.Resources != 1 || !slices.Equal(got.Removed, []string{"t.b"}) {
		t.Fatalf("change = %+v, want current %s, 1 resource, t.b removed", got, versions[0].ID)
	}
}

// TestReadWriteChangeFailsClosed sends hostile written states straight to the
// read, as if the adapter did not bound the body. The read refuses each one
// and gives no partial change. A state in the envelope of the client is a
// known condition and gives no resource data.
func TestReadWriteChangeFailsClosed(t *testing.T) {
	t.Parallel()

	deep := `{"resources":` + strings.Repeat(
		"[",
		workspace.MaxStateDepth+1,
	) + strings.Repeat(
		"]",
		workspace.MaxStateDepth+1,
	) +
		"}"

	cases := []struct {
		name string
		next string
		want error
	}{
		{
			"a state above the size of a version", `{"resources":[],"pad":"` + strings.Repeat("x", 600) + `"}`,
			workspace.ErrTooLarge,
		},
		{"a state that nests too deep", deep, workspace.ErrStateBound},
		{"a document that is not a state", `[1,2]`, workspace.ErrInvalidState},
		{"a document that is not JSON", `{"resources":`, workspace.ErrInvalidState},
		{
			"a resource entry that the server cannot read", `{"resources":[{"type":"t","name":"a","instances":1}]}`,
			workspace.ErrInvalidState,
		},
		{
			"a false encryption envelope",
			`{"encrypted_data":"x","resources":[{"type":"t","name":"a","instances":[{}]}]}`,
			workspace.ErrInvalidState,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRollbackFixture(t)

			got, err := f.svc.ReadWriteChange(t.Context(), f.ws.ID, []byte(tc.next))
			if !errors.Is(err, tc.want) {
				t.Fatalf("ReadWriteChange() = %+v, %v, want %v", got, err, tc.want)
			}

			if got.Resources != 0 || got.Removed != nil || got.Current != "" {
				t.Fatalf("ReadWriteChange() gave a partial change %+v", got)
			}
		})
	}

	f := newRollbackFixture(t)

	got, err := f.svc.ReadWriteChange(t.Context(), f.ws.ID, []byte(envelope))
	if err != nil || !got.Encrypted || got.Resources != 0 || got.Removed != nil {
		t.Fatalf("ReadWriteChange(envelope) = %+v, %v, want an encrypted change with no resource data", got, err)
	}
}

// TestWriteStateExpectingTheCurrentVersion proves that a write that names
// the current version that the gates read writes only if that version is
// still current, and leaves no pending version when it is not.
func TestWriteStateExpectingTheCurrentVersion(t *testing.T) {
	t.Parallel()

	f := lockedFixture(t)
	ctx := t.Context()

	stale := workspace.StateVersionID("sv-stale")
	none := workspace.StateVersionID("")

	write := func(serial int, expect *workspace.StateVersionID) (workspace.StateVersion, error) {
		return f.svc.WriteState(ctx, f.ws.ID,
			workspace.StreamInput{Holder: "alice", LockID: "lock-1", MD5: "", ExpectCurrent: expect},
			streamAuthority(noOverrides(), nil), strings.NewReader(streamDoc("lin-w", serial)))
	}

	if _, err := write(1, &stale); !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("write expecting a version that is not current = %v, want ErrConcurrentModification", err)
	}

	if _, err := f.svc.Current(ctx, f.ws.ID); !errors.Is(err, workspace.ErrNoState) {
		t.Fatalf("current after the refused write = %v, want ErrNoState", err)
	}

	first, err := write(1, &none)
	if err != nil {
		t.Fatalf("write expecting no state = %v", err)
	}

	if _, err := write(2, &none); !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("write expecting no state over a state = %v, want ErrConcurrentModification", err)
	}

	current := first.ID
	if _, err := write(2, &current); err != nil {
		t.Fatalf("write expecting the current version = %v", err)
	}
}

func TestReadWriteChangeEncryptedCurrent(t *testing.T) {
	t.Parallel()

	f := newRollbackFixture(t)
	versions := pushStates(t, f, envelope)

	got, err := f.svc.ReadWriteChange(t.Context(), f.ws.ID, []byte(stateAB))
	if err != nil || got.Current != versions[0].ID || !got.Encrypted || got.Resources != 0 || got.Removed != nil {
		t.Fatalf("plain write over encrypted state = %+v, %v, want only the version and encryption flag", got, err)
	}

	_, err = f.svc.ReadWriteChange(t.Context(), f.ws.ID, []byte(`{"resources":1}`))
	if !errors.Is(err, workspace.ErrInvalidState) {
		t.Fatalf("malformed resources over encrypted state = %v, want ErrInvalidState", err)
	}
}
