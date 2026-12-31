package audit_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
)

// pruneCounter is a name count store whose prune appends the entry of each
// batch to the server scope of the audit store, as the SQL stores do in the
// transaction of the batch. It deletes nothing.
type pruneCounter struct {
	authgate.NameLockCounter

	audit *memAuditStore
}

func (c pruneCounter) PruneNameLocks(
	ctx context.Context, _ time.Duration, _, _ int, e audit.Entry,
) (int64, error) {
	if _, err := c.audit.AppendServer(ctx, e); err != nil {
		return 0, err
	}

	return 0, nil
}

// expiryRedactor is a history.Redactor that writes only the audit entry of
// the redaction to the audit store.
type expiryRedactor struct {
	audit *memAuditStore
}

func (r expiryRedactor) Redact(
	ctx context.Context, rec history.Redaction, _ []string, e audit.Entry, fence namespace.Fence,
) (history.Redaction, error) {
	if _, err := r.audit.Append(ctx, fence, e); err != nil {
		return history.Redaction{}, err
	}

	return rec, nil
}

// purposePrincipal returns the housekeeping principal of the purpose name.
func purposePrincipal(t *testing.T, name string) identity.Principal {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(name)
	if !ok {
		t.Fatalf("no housekeeping purpose named %q", name)
	}

	return principal.Housekeeping(purpose)
}

// retentionUnit returns the object of the unit that the retention case
// expires an item of.
func retentionUnit(t *testing.T) identity.Object {
	t.Helper()

	unit, err := identity.UnitObject("pulumi", "acme", "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	// The object carries the stable ID of the unit of the item: the expiry
	// refuses a name-only object.
	return unit.WithUnitID("stk-web")
}

// grantPrune gives the principal of the name-lock prune its action.
func grantPrune(t *testing.T, g *housekeepingtest.Grants) {
	t.Helper()

	g.Grant(purposePrincipal(t, "name-lock-prune").Subject, identity.ActionServerPruneNameLocks,
		identity.ServerObject())
}

// grantRetention gives the principal of the retention unit:redact on the unit.
func grantRetention(t *testing.T, g *housekeepingtest.Grants) {
	t.Helper()

	g.Grant(purposePrincipal(t, "history-retention").Subject, identity.ActionUnitRedact, retentionUnit(t))
}

// noGrant gives no grant.
func noGrant(*testing.T, *housekeepingtest.Grants) {}

// runNameLockPrune runs the prune of the name counts as its principal, and
// returns its error.
func runNameLockPrune(t *testing.T, store *memAuditStore, authz identity.Authorizer) error {
	t.Helper()

	_, err := localusersvc.PruneLocks(t.Context(), localusersvc.PruneConfig{
		Principal: purposePrincipal(t, "name-lock-prune"), Authorizer: authz, Audit: store,
		Locks: pruneCounter{NameLockCounter: nil, audit: store}, Clock: localusersvc.NewPruneClock(time.Now),
	})

	return err
}

// runRetention runs the expiry of one item of the namespace acme as the
// principal of the retention, and returns its error.
func runRetention(t *testing.T, store *memAuditStore, authz identity.Authorizer) error {
	t.Helper()

	self := purposePrincipal(t, "history-retention")
	unit := retentionUnit(t)

	x, err := history.NewExpirer(history.ExpirerConfig{
		Redactor: expiryRedactor{audit: store}, Housekeeping: self, Authorizer: authz, Denials: store, Now: nil,
	})
	if err != nil {
		t.Fatalf("new expirer: %v", err)
	}

	r := history.Redaction{
		At: time.Time{}, Item: history.ItemRef{
			Unit: history.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-web"},
			Kind: secret.ItemKind("plan"), Item: "plan-1",
		},
		ID: history.NewRedactionID(), By: history.Actor{Subject: "", TokenID: "", JobID: ""},
		Reason: "", Cause: history.CauseRetention, ItemKey: "", AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
	}

	_, err = x.Expire(t.Context(), unit, r, nil, namespace.Fence{Namespace: "acme", FailoverVersion: 1})

	return err
}

// TestSweepEntryNamesItsPrincipal is the hostile table of the HTTP handler
// layer for the entries of the housekeeping sweeps. A sweep writes its entry,
// allowed or denied, and GET /api/audit/entries and GET
// /api/audit/entries/{sequence} answer that entry with the principal of the
// sweep in subject, never @server.
func TestSweepEntryNamesItsPrincipal(t *testing.T) {
	t.Parallel()

	cases := []struct {
		run     func(t *testing.T, store *memAuditStore, authz identity.Authorizer) error
		grant   func(t *testing.T, g *housekeepingtest.Grants)
		name    string
		scope   string
		subject string
		denied  bool
	}{
		{
			run: runNameLockPrune, grant: grantPrune, name: "name-lock prune allowed", scope: "@server",
			subject: "housekeeping:name-lock-prune", denied: false,
		},
		{
			run: runNameLockPrune, grant: noGrant, name: "name-lock prune denied", scope: "@server",
			subject: "housekeeping:name-lock-prune", denied: true,
		},
		{
			run: runRetention, grant: grantRetention, name: "history retention allowed", scope: "acme",
			subject: "housekeeping:history-retention", denied: false,
		},
		{
			run: runRetention, grant: noGrant, name: "history retention denied", scope: "acme",
			subject: "housekeeping:history-retention", denied: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler, store := newEnforcingHandler(t, selectiveAuthorizer{deny: map[identity.Action]bool{}})

			grants := housekeepingtest.NewGrants()
			tc.grant(t, grants)

			if err := tc.run(t, store, grants); (err != nil) != tc.denied {
				t.Fatalf("sweep err = %v, want denied %t", err, tc.denied)
			}

			var list listEntriesDoc

			target := "/api/audit/entries?organization=" + tc.scope
			if status := getJSON(t, handler, target, &list); status != 200 {
				t.Fatalf("GET %s answers %d", target, status)
			}

			if len(list.Entries) != 1 {
				t.Fatalf("GET %s = %d entries, want 1", target, len(list.Entries))
			}

			checkSweepSubject(t, list.Entries[0].Subject, tc.subject)

			var one listEntriesItem

			target = "/api/audit/entries/" + strconv.FormatInt(list.Entries[0].Sequence, 10) +
				"?organization=" + tc.scope
			if status := getJSON(t, handler, target, &one); status != 200 {
				t.Fatalf("GET %s answers %d", target, status)
			}

			checkSweepSubject(t, one.Subject, tc.subject)
		})
	}
}

// checkSweepSubject fails t when got is not want, or names the server.
func checkSweepSubject(t *testing.T, got, want string) {
	t.Helper()

	if got != want || got == history.ServerSubject {
		t.Fatalf("subject = %q, want %q", got, want)
	}
}
