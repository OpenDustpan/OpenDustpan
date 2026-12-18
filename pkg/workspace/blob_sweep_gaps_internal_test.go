package workspace

// Hostile checks of the guards of the blob sweep, each sent to the guard alone:
// the returned write error of a denial entry, and the grant check of the delete
// of expired content. This file is an internal test, because both guards are
// unexported and the public paths log the error of a sweep.

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errSweepAuditDown is the error of failingServerAudit.
var errSweepAuditDown = errors.New("audit log down")

// failingServerAudit is an audit.ServerStore whose every append fails.
type failingServerAudit struct{}

func (failingServerAudit) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errSweepAuditDown
}

// TestBlobSweepDenialReturnsTheWriteError proves that a denied blob sweep whose
// denial entry cannot be written returns the write error with the refusal. A
// caller then sees that the refusal has no audit entry.
func TestBlobSweepDenialReturnsTheWriteError(t *testing.T) {
	t.Parallel()

	e := newScopeService(t)
	e.svc.blobSweep.Authorizer = housekeepingtest.NewGrants()
	e.svc.blobSweep.Audit = failingServerAudit{}

	err := e.svc.authorizeBlobSweep(t.Context())
	if !errors.Is(err, errSweepAuditDown) {
		t.Errorf("authorize = %v, want the write error of the denial entry", err)
	}

	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errBlobSweepRefused) {
		t.Errorf("authorize = %v, want the refusal too", err)
	}
}

// TestExpiredContentDeleteNeedsTheSweepGrant sends the delete of the content of
// an expired version to deleteExpiredBlobs with an authorizer that holds no
// grant. The delete must keep the blob, return the refusal and write one
// denial entry. With the grant, the same call deletes the blob. A list with no
// content asks the authorizer nothing.
func TestExpiredContentDeleteNeedsTheSweepGrant(t *testing.T) {
	t.Parallel()

	cases := []expiredCase{
		{
			name: "no grant", grant: false, expired: []StateVersion{versionOf("sv-1", ownBlob)},
			kept: true, denials: 1, asked: 1,
		},
		{
			name: "the grant", grant: true, expired: []StateVersion{versionOf("sv-1", ownBlob)},
			kept: false, denials: 0, asked: 1,
		},
		{
			name: "no content", grant: false, expired: []StateVersion{versionOf("sv-1", "")},
			kept: true, denials: 0, asked: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newScopeService(t)
			grants := housekeepingtest.NewGrants()
			if tc.grant {
				grants = housekeepingtest.Allowing(e.svc.blobSweep.Principal.Subject, identity.ActionServerSweepBlobs)
			}
			log := housekeepingtest.NewAuditLog()
			e.svc.blobSweep.Authorizer, e.svc.blobSweep.Audit = grants, log

			err := e.svc.deleteExpiredBlobs(t.Context(), e.ws, tc.expired)
			checkExpiredDelete(t, e, err, tc)

			if got := len(log.Entries()); got != tc.denials {
				t.Errorf("denial entries = %d, want %d", got, tc.denials)
			}

			if got := grants.Asked(); got != tc.asked {
				t.Errorf("authorizer asked %d times, want %d", got, tc.asked)
			}
		})
	}
}

// expiredCase is one case of TestExpiredContentDeleteNeedsTheSweepGrant.
type expiredCase struct {
	name    string
	grant   bool
	expired []StateVersion
	kept    bool
	denials int
	asked   int64
}

// checkExpiredDelete checks the result of deleteExpiredBlobs: the refusal of
// the sweep when the case expects a denial, else no error, and whether ownBlob
// is kept.
func checkExpiredDelete(t *testing.T, e *scopeServices, err error, tc expiredCase) {
	t.Helper()

	refused := tc.denials == 1
	if refused != errors.Is(err, errBlobSweepRefused) || (!refused && err != nil) {
		t.Errorf("delete = %v, want the refusal of the sweep: %v", err, refused)
	}

	e.store.mu.Lock()
	_, ok := e.store.objects[ownBlob]
	e.store.mu.Unlock()

	if ok != tc.kept {
		t.Errorf("blob %s kept = %v, want %v", ownBlob, ok, tc.kept)
	}
}
