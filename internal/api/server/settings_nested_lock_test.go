package server_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/identity"
)

// storeUsingAuthorizer allows each call. For the action of the IP allowlist
// of a namespace it calls use first, as the gate of the IP allowlists uses the
// store in an authorization.
type storeUsingAuthorizer struct {
	allowAll

	use *atomic.Pointer[func(ctx context.Context)]
}

func (a storeUsingAuthorizer) Authorize(
	ctx context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	if use := a.use.Load(); use != nil && action == identity.ActionNamespaceManageIPAllowlist {
		(*use)(ctx)
	}

	return nil
}

// TestNamespaceSettingsPatchChecksReadsOutsideTheWrite proves that the check
// of the settings that the caller may read does not run in the transaction of
// the change. There, an audit entry of the check waits for the lock that the
// change holds, and with Close waiting both wait with no end. Here the check
// itself closes the store, so a check that runs in the transaction never ends.
func TestNamespaceSettingsPatchChecksReadsOutsideTheWrite(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		start func(st *sqlite.Store) error
	}{{"the check writes an audit entry", nil}, {"the check closes the store", (*sqlite.Store).Close}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			patchWhileChecking(t, tt.start)
		})
	}
}

// patchWhileChecking changes a setting of a namespace while the authorization
// writes an audit entry. A start that is not nil runs before the entry.
func patchWhileChecking(t *testing.T, start func(st *sqlite.Store) error) {
	t.Helper()

	authz := storeUsingAuthorizer{allowAll: allowAll{}, use: &atomic.Pointer[func(context.Context)]{}}
	e := namespaceListEnv(t, authz)
	etag := readNamespaceSettings(t, e).header.Get("ETag")

	var uses atomic.Int64

	use := func(ctx context.Context) {
		uses.Add(1)

		if start != nil {
			if err := start(e.st); err != nil {
				t.Errorf("start: %v", err)
			}
		}

		_, err := e.st.AppendServer(ctx, policyChangeEntry(time.UnixMilli(1_700_000_000_000).UTC()))
		if err != nil && start == nil {
			t.Errorf("audit entry of the check: %v", err)
		}
	}
	authz.use.Store(&use)

	r := e.patch(t, tokenPatch(settingsNSURL, etag, "key-lock", `{"test.nsLimit":6}`))
	if start == nil && r.status != http.StatusOK {
		t.Errorf("status = %d, want 200: %s", r.status, r.body)
	}

	if uses.Load() == 0 {
		t.Error("the change did not check the action of the list")
	}
}
