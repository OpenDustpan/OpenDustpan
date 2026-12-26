package workspace_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// stateWith returns a plain state with the text resources as its list of resources.
func stateWith(resources string) string {
	return `{"version":4,"terraform_version":"1.10.0","serial":1,"lineage":"l1","outputs":{},"resources":` +
		resources + `}`
}

// TestRemainingResources proves that only a state that the server can read gives a
// count, so a damaged or an encrypted state never looks like an empty workspace.
func TestRemainingResources(t *testing.T) {
	t.Parallel()

	const (
		data    = `{"mode":"data","type":"a","name":"d","instances":[{}]}`
		managed = `{"mode":"managed","type":"a","name":"m","instances":[{},{}]}`
	)

	tests := []struct {
		name  string
		state string
		want  int64
		err   error
	}{
		{"no resource", stateWith(`[]`), 0, nil},
		{"a data source only", stateWith(`[` + data + `]`), 0, nil},
		{"two instances and a data source", stateWith(`[` + managed + `,` + data + `]`), 2, nil},
		{"a resource with no instance", stateWith(`[{"mode":"managed","instances":[]}]`), 0, nil},
		{"an encrypted state that the check before missed", envelope, 0, workspace.ErrInvalidState},
		{"no list of resources", `{"version":4,"serial":1,"lineage":"l1"}`, 0, workspace.ErrInvalidState},
		{"null as the list of resources", stateWith(`null`), 0, workspace.ErrInvalidState},
		{"a text as the list of resources", stateWith(`"none"`), 0, workspace.ErrInvalidState},
		{"a resource with no mode", stateWith(`[{"type":"a","instances":[{}]}]`), 0, workspace.ErrInvalidState},
		{"an unknown mode", stateWith(`[{"mode":"ephemeral","instances":[{}]}]`), 0, workspace.ErrInvalidState},
		{
			"a repeated list", `{"version":4,"resources":[` + managed + `],"resources":[]}`, 0,
			workspace.ErrInvalidState,
		},
		{
			"a list in two letter cases", `{"version":4,"resources":[` + managed + `],"Resources":[]}`, 0,
			workspace.ErrInvalidState,
		},
		{
			"a mode in two letter cases", stateWith(`[{"mode":"managed","Mode":"data","instances":[{}]}]`), 0,
			workspace.ErrInvalidState,
		},
		{
			"an old version",
			`{"version":3,"modules":[{"resources":{"a":{}}}],"resources":[]}`,
			0,
			workspace.ErrInvalidState,
		},
		{"no list of instances", stateWith(`[{"mode":"managed"}]`), 0, workspace.ErrInvalidState},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := workspace.CountRemaining([]byte(tc.state))
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("count = %d, %v; want %d, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

// TestRemainingResourcesThroughService proves that the service reads the current state,
// and that a workspace with no state holds nothing.
func TestRemainingResourcesThroughService(t *testing.T) {
	t.Parallel()

	f := newMaskedFixture(t)

	if n, err := f.svc.RemainingResources(t.Context(), f.ws.ID); n != 0 || err != nil {
		t.Fatalf("RemainingResources with no state = %d, %v; want 0", n, err)
	}

	if n, err := f.svc.RemainingResources(t.Context(), "ws-unknown"); n != 0 || !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("RemainingResources of no workspace = %d, %v; want ErrNotFound", n, err)
	}

	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "destroy"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	f.pushMasked(t, 1, stateWith(`[{"mode":"managed","type":"a","name":"m","instances":[{}]}]`), maskedRendering())

	if n, err := f.svc.RemainingResources(t.Context(), f.ws.ID); n != 1 || err != nil {
		t.Fatalf("RemainingResources = %d, %v; want 1", n, err)
	}
}

// TestRemainingResourcesEncryptedThroughService proves that the count of an encrypted
// state fails.
func TestRemainingResourcesEncryptedThroughService(t *testing.T) {
	t.Parallel()

	f := newMaskedFixture(t)
	if _, err := f.svc.Lock(t.Context(), f.ws.ID, "alice", "destroy"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	f.pushMasked(t, 1, envelope, maskedRendering())

	n, err := f.svc.RemainingResources(t.Context(), f.ws.ID)
	if n != 0 || !errors.Is(err, workspace.ErrClientEncrypted) {
		t.Fatalf("RemainingResources = %d, %v; want ErrClientEncrypted", n, err)
	}

	// The client that has the key reads the same serial and the same lineage.
	plain, err2 := workspace.CountState([]byte(stateWith(`[]`)))
	if named, ok := errors.AsType[*workspace.EncryptedStateError](err); err2 != nil || !ok ||
		named.Name != plain.Name {
		t.Fatalf("names = %v and %+v, %v; want one name", err, plain, err2)
	}
}

// TestCountState proves that a count names its state, and that a state with no name gives
// no count.
func TestCountState(t *testing.T) {
	t.Parallel()

	const empty = `"version":4,"resources":[]`

	first, err := workspace.CountState([]byte(`{` + empty + `,"serial":1,"lineage":"l1"}`))
	if err != nil || first.Resources != 0 || len(first.Name) != 64 {
		t.Fatalf("CountState = %+v, %v; want 0 resources in a named state", first, err)
	}

	for name, state := range map[string]string{
		"another serial":  `{` + empty + `,"serial":2,"lineage":"l1"}`,
		"another lineage": `{` + empty + `,"serial":1,"lineage":"l2"}`,
	} {
		if other, err := workspace.CountState([]byte(state)); err != nil || other.Name == first.Name {
			t.Errorf("%s: CountState = %+v, %v; want another name than %s", name, other, err, first.Name)
		}
	}

	for name, state := range map[string]string{
		"no output":                    ``,
		"a message":                    `No state file was found!`,
		"no serial":                    `{` + empty + `,"lineage":"l1"}`,
		"no lineage":                   `{` + empty + `,"serial":1}`,
		"an empty lineage":             `{` + empty + `,"serial":1,"lineage":""}`,
		"a serial that is a text":      `{` + empty + `,"serial":"1","lineage":"l1"}`,
		"a serial in two letter cases": `{` + empty + `,"serial":1,"Serial":2,"lineage":"l1"}`,
		"two documents":                `{` + empty + `,"serial":1,"lineage":"l1"}{}`,
		"an encrypted state":           envelope,
	} {
		if got, err := workspace.CountState([]byte(state)); !errors.Is(err, workspace.ErrInvalidState) ||
			got != (workspace.StateCount{Resources: 0, Name: ""}) {
			t.Errorf("%s: CountState = %+v, %v; want ErrInvalidState", name, got, err)
		}
	}
}
