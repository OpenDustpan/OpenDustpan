package tfe_test

import (
	"errors"
	"net/http"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// errPoolStoreDown is the error of a pool lookup whose store does not answer.
var errPoolStoreDown = errors.New("pool store down")

// lookupRow is one row of TestTfeAgentTokenLookup.
type lookupRow struct {
	name  string
	authz identity.Authorizer
	// pools is the lookup of the handler. With nilPools the handler gets no
	// lookup, and pools only counts zero reads.
	pools    *stubPools
	nilPools bool
	id       string
	status   int
	// code is the error code of the answer, or "" for any code.
	code string
	// reads is the number of lookups that the request makes.
	reads int
	// refusal is true for the one row that gets the refusal and its entry.
	refusal bool
}

// lookupRows returns the rows of TestTfeAgentTokenLookup.
func lookupRows() []lookupRow {
	manageAcme := runnerGrants{manage: map[namespace.Name]bool{"acme": true}, read: nil}
	readAcme := runnerGrants{manage: nil, read: map[namespace.Name]bool{"acme": true}}
	failing := &stubPools{mu: sync.Mutex{}, pools: nil, err: errPoolStoreDown, reads: 0}
	tooLong := "rp-" + "a0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	otherID := &stubPools{
		mu: sync.Mutex{}, pools: map[string]runner.Pool{acmePoolID: testPool(globexPoolID, "acme")}, err: nil, reads: 0,
	}
	badNamespace := &stubPools{
		mu: sync.Mutex{}, pools: map[string]runner.Pool{acmePoolID: testPool(acmePoolID, "Not Valid!")}, err: nil,
		reads: 0,
	}

	return []lookupRow{
		{
			name: "unknown pool ID", authz: manageAcme, pools: newStubPools(), nilPools: false, id: unknownPool,
			status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 1, refusal: false,
		},
		{
			name: "pool ID of another kind", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: "ws-test123", status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 0, refusal: false,
		},
		{
			name: "pool ID with upper case", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: "rp-ACME0123", status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 0, refusal: false,
		},
		{
			name: "pool ID with an escaped dot segment", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: "rp-%2e%2e", status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 0, refusal: false,
		},
		{
			name: "pool ID prefix only", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: "rp-", status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 0, refusal: false,
		},
		{
			name: "pool ID without the prefix", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: "acme0123", status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 0, refusal: false,
		},
		{
			name: "pool row with another ID than the one asked", authz: manageAcme, pools: otherID, nilPools: false,
			id: acmePoolID, status: http.StatusInternalServerError, code: errcode.ServerInternal, reads: 1,
			refusal: false,
		},
		{
			name: "pool row with a namespace name that is not valid", authz: manageAcme, pools: badNamespace,
			nilPools: false, id: acmePoolID, status: http.StatusInternalServerError, code: errcode.ServerInternal,
			reads: 1, refusal: false,
		},
		{
			name: "pool ID that is too long", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: tooLong, status: http.StatusNotFound, code: errcode.RunnerNotFound, reads: 0, refusal: false,
		},
		{
			name: "pool in another namespace", authz: manageAcme, pools: newStubPools(), nilPools: false,
			id: globexPoolID, status: http.StatusForbidden, code: "", reads: 1, refusal: false,
		},
		{
			name: "holder of the namespace without the grant", authz: readAcme, pools: newStubPools(),
			nilPools: false, id: acmePoolID, status: http.StatusForbidden, code: "", reads: 1, refusal: false,
		},
		{
			name: "authorizer that fails", authz: failingAuthorizer{}, pools: newStubPools(), nilPools: false,
			id: acmePoolID, status: http.StatusInternalServerError, code: errcode.ServerInternal, reads: 1,
			refusal: false,
		},
		{
			name: "lookup that fails", authz: manageAcme, pools: failing, nilPools: false, id: acmePoolID,
			status: http.StatusInternalServerError, code: errcode.ServerInternal, reads: 1, refusal: false,
		},
		{
			name: "nil lookup", authz: manageAcme, pools: newStubPools(), nilPools: true, id: acmePoolID,
			status: http.StatusInternalServerError, code: errcode.ServerInternal, reads: 0, refusal: false,
		},
		{
			name: "holder of the grant", authz: manageAcme, pools: newStubPools(), nilPools: false, id: acmePoolID,
			status: http.StatusForbidden, code: errcode.RunnerTFEAgentTokenRefused, reads: 1, refusal: true,
		},
	}
}

// TestTfeAgentTokenLookup sends hostile agent token requests directly to the
// handler, one row for each guard of the pool lookup: the check of the pool
// ID, the lookup, the grant on the namespace of the pool and the fail-closed
// answers. No row stores a token, and only the refusal row writes the
// refusal entry.
func TestTfeAgentTokenLookup(t *testing.T) {
	t.Parallel()

	for _, tc := range lookupRows() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkLookupRow(t, &tc)
		})
	}
}

// checkLookupRow sends the request of tc to a new handler and checks the
// answer, the number of lookups and the refusal entries.
func checkLookupRow(t *testing.T, tc *lookupRow) {
	t.Helper()

	var pools runner.PoolReader
	if !tc.nilPools {
		pools = tc.pools
	}

	entries := newTestAudit()
	got := postAgentToken(t, newAgentTokenHandler(t, tc.authz, pools, entries), tc.id)

	if got.status != tc.status {
		t.Fatalf("status = %d, want %d (%s)", got.status, tc.status, got.body)
	}

	if tc.code != "" && got.code != tc.code {
		t.Fatalf("code = %q, want %q (%s)", got.code, tc.code, got.body)
	}

	if !tc.refusal && got.code == errcode.RunnerTFEAgentTokenRefused {
		t.Fatalf("answer = %s, want no refusal before the lookup and the grant pass", got.body)
	}

	if reads := tc.pools.readCount(); reads != tc.reads {
		t.Fatalf("lookups = %d, want %d", reads, tc.reads)
	}

	if refusals := len(refusalEntries(entries)); refusals > 1 || (refusals == 1) != tc.refusal {
		t.Fatalf("refusal entries = %d, want the entry only on the refusal row", refusals)
	}

	checkNoStoredToken(t, entries)
}
