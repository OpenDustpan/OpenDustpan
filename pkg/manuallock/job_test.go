package manuallock_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
)

// TestJobChangesNoManualLock calls the service with an Authorizer that allows
// every action. A principal with any mark of a job token changes no lock, on any
// kind of object, and the store is not called.
func TestJobChangesNoManualLock(t *testing.T) {
	t.Parallel()

	job := person("alice")
	job.JobID, job.Credential = "job-a", identity.CredentialJobToken

	onlyID := person("alice")
	onlyID.JobID = "job-a"

	onlyCredential := person("alice")
	onlyCredential.Credential = identity.CredentialJobToken

	principals := map[string]identity.Principal{
		"job token": job, "job ID with an access token": onlyID, "job token with no job ID": onlyCredential,
	}
	targets := map[string]manuallock.Target{
		"unit":       manuallock.UnitTarget(webUnit()),
		"collection": manuallock.CollectionTarget(paymentsRef()),
		"namespace":  acmeTarget(),
	}

	for pn, p := range principals {
		for tn, target := range targets {
			t.Run(pn+"/"+tn, func(t *testing.T) {
				t.Parallel()

				wantNoLockChange(t, p, target)
			})
		}
	}
}

// wantNoLockChange makes each change of a lock on target as p, with an
// Authorizer that allows every action, and wants a refusal without a store call.
func wantNoLockChange(t *testing.T, p identity.Principal, target manuallock.Target) {
	t.Helper()

	store := newStore()
	svc := newServiceWith(t, store, allowAll())

	_, lockErr := svc.Lock(t.Context(), p, target, "freeze", entry())

	for call, err := range map[string]error{
		"Lock":        lockErr,
		"Unlock":      svc.Unlock(t.Context(), p, target, entry()),
		"ForceUnlock": svc.ForceUnlock(t.Context(), p, target, entry()),
	} {
		if !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s = %v, want ErrDenied", call, err)
		}
	}

	if len(store.put) != 0 || len(store.removed) != 0 || store.forced != 0 {
		t.Errorf("store called: put=%d removed=%d forced=%d, want none",
			len(store.put), len(store.removed), store.forced)
	}
}
