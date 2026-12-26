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
}
