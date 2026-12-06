package principaltest

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// unchangedDisableScope is the namespace of UnchangedDisableReadIsScoped.
const unchangedDisableScope = namespace.Name("unchanged-bg-team")

// UnchangedDisableRead is the read of a store adapter that explains a disable
// of the principal id that changed no row. It runs in one transaction of the
// store and returns the error of the disable.
type UnchangedDisableRead func(ctx context.Context, id string) error

// UnchangedDisableReadIsScoped is a conformance case for a store adapter.
// Each adapter runs it from its own top-level test with a new store and its
// read after a disable that changed no row.
//
// A disable through the store runs the check before the write first, and that
// check refuses the last enabled break-glass account alone. So a test through
// the store cannot reach the read after the write. This case calls that read
// directly, as if every other layer failed.
//
// It proves that the read counts the scope of the principal. The last enabled
// break-glass person of a namespace gets ErrNoWorkingBreakGlass, also while
// an installation break-glass person stays enabled. A person of another scope
// never counts.
func UnchangedDisableReadIsScoped(t *testing.T, s principal.Store, read UnchangedDisableRead) {
	t.Helper()

	store, ok := s.(workingBreakGlassStore)
	if !ok {
		t.Skip("the store keeps no passkeys, grants or namespaces")
	}

	ctx := t.Context()

	countCreateNamespace(t, store, unchangedDisableScope)

	// One enabled break-glass person of the installation, and one enabled
	// and one disabled break-glass person of the namespace.
	breakGlassPerson(t, store, "prn-unchanged-inst", "unchanged-installation")
	countNamespaceBreakGlass(t, store, unchangedDisableScope, "prn-unchanged-last")
	countNamespaceBreakGlass(t, store, unchangedDisableScope, "prn-unchanged-off")

	if err := store.DisablePrincipal(ctx, "prn-unchanged-off", entry()); err != nil {
		t.Fatalf("disable of one of two break-glass persons of a namespace: %v", err)
	}

	for _, tc := range []struct {
		name string
		id   string
		want error
	}{
		{
			name: "the last enabled break-glass person of a namespace, while one of the installation stays enabled",
			id:   "prn-unchanged-last",
			want: principal.ErrNoWorkingBreakGlass,
		},
		{
			name: "the last enabled break-glass person of the installation",
			id:   "prn-unchanged-inst",
			want: principal.ErrNoWorkingBreakGlass,
		},
		{
			name: "a disabled break-glass person of a namespace",
			id:   "prn-unchanged-off",
			want: principal.ErrDisabled,
		},
		{
			name: "a principal that does not exist",
			id:   "prn-unchanged-missing",
			want: principal.ErrNotFound,
		},
	} {
		wantErr(t, "read after an unchanged disable of "+tc.name, read(ctx, tc.id), tc.want)
	}

	// The read changes nothing.
	wantEnabled(t, store, "prn-unchanged-last")
	wantEnabled(t, store, "prn-unchanged-inst")
}
