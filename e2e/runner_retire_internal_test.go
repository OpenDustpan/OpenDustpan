//go:build e2e

package e2e

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ClaimHeartbeat signs a heartbeat that reports the original claim.
func (r *FakeRunner) ClaimHeartbeat(t *testing.T, operation string) (int, []byte) {
	t.Helper()
	return r.call(t.Context(), t, protocol.PathHeartbeat, protocol.Heartbeat{Claims: []string{operation}, Free: 0})
}

// CheckStoredRetirement reads the committed state before another poll can
// replace the claim. JobOperation would restart a binary server here.
func (e *Env) CheckStoredRetirement(t *testing.T, id, pool, sessionID string, work *protocol.Work) {
	t.Helper()
	if UseBinaryServer() {
		return
	}

	var expired durable.Claim
	var members interface {
		runner.MemberStore
		runner.SessionStore
	}
	switch st := e.inprocess.(type) {
	case *sqlite.Store:
		members = st.Runners()
	case *postgres.Store:
		// PostgreSQL retains the operation and token for an expiry at epoch.
		// SQLite returns an empty claim when the owner is null.
		expired = durable.Claim{
			Operation: durable.ID(work.Operation),
			Owner:     "",
			Token:     work.Token,
			ExpiresAt: time.UnixMilli(0).UTC(),
		}
		members = st.Runners()
	default:
		t.Fatal("no runner store")
	}

	checkRetiredMember(t, members, id, pool)
	ctx := t.Context()
	op := e.JobOperation(ctx, t, work.Operation)
	if op.State != durable.StateRunning || op.Attempt != 1 || op.Claim != expired {
		t.Fatal("retirement did not clear the live claim")
	}
	if _, err := members.Session(ctx, sessionID); !errors.Is(err, runner.ErrRetired) {
		t.Fatal("stored session did not report retirement before takeover")
	}
}

func checkRetiredMember(t *testing.T, members runner.MemberStore, id, pool string) {
	t.Helper()
	rn, err := members.Runner(t.Context(), id)
	if err != nil || rn.ID != id || rn.Pool != pool || rn.Namespace != Namespace || rn.RetiredAt.IsZero() {
		t.Fatal("retirement did not preserve the retired runner in its pool")
	}
}
