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

// startStoreClose starts Close of st and returns when Close waits for the lock
// of the store, or when it closed the store. A read of the store blocks while
// Close waits.
func startStoreClose(ctx context.Context, st *sqlite.Store) {
	go func() {
		//nolint:errcheck // The test closes the store again, and only the wait matters here.
		_ = st.Close()
	}()

	for {
		read := make(chan error, 1)

		go func() { read <- st.Ping(ctx) }()

		select {
		case err := <-read:
			if err != nil {
				return
			}
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

// TestNamespaceSettingsPatchChecksReadsOutsideTheWrite proves that the check
// of the settings that the caller may read does not run in the transaction of
// the change. There, an audit entry of the check waits for the lock that the
// change holds, and with Close waiting both wait with no end.
func TestNamespaceSettingsPatchChecksReadsOutsideTheWrite(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		start func(ctx context.Context, st *sqlite.Store)
	}{{"the check writes an audit entry", nil}, {"Close waits", startStoreClose}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			patchWhileChecking(t, tt.start)
		})
	}
}

// patchWhileChecking changes a setting of a namespace while the authorization
// writes an audit entry. A start that is not nil runs before the entry.
func patchWhileChecking(t *testing.T, start func(ctx context.Context, st *sqlite.Store)) {
	t.Helper()

	authz := storeUsingAuthorizer{allowAll: allowAll{}, use: &atomic.Pointer[func(context.Context)]{}}
	e := namespaceListEnv(t, authz)
	etag := readNamespaceSettings(t, e).header.Get("ETag")

	var uses atomic.Int64

	use := func(ctx context.Context) {
		uses.Add(1)

		if start != nil {
			start(ctx, e.st)
		}

		_, err := e.st.AppendServer(ctx, policyChangeEntry(time.UnixMilli(1_700_000_000_000).UTC()))
		if err != nil && start == nil {
			t.Errorf("audit entry of the check: %v", err)
		}
	}
	authz.use.Store(&use)

	done := make(chan response, 1)

	go func() { done <- e.patch(t, tokenPatch(settingsNSURL, etag, "key-lock", `{"test.nsLimit":6}`)) }()

	select {
	case r := <-done:
		if start == nil && r.status != http.StatusOK {
			t.Errorf("status = %d, want 200: %s", r.status, r.body)
		}
	case <-time.After(time.Minute):
		t.Fatal("the change and Close wait for each other")
	}

	if uses.Load() == 0 {
		t.Error("the change did not check the action of the list")
	}
}
