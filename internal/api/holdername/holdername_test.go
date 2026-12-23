package holdername_test

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
)

// caller returns the principal alice with credential and job.
func caller(credential identity.Credential, job string) identity.Principal {
	return identity.Principal{
		Subject: "alice", DisplayName: "Alice", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: credential, JobID: job,
	}
}

// TestNameOfAPrincipal proves that only a caller with no mark of a job token sees
// a subject, and that a request with no caller sees none.
func TestNameOfAPrincipal(t *testing.T) {
	t.Parallel()

	as := func(credential identity.Credential, job string) func() context.Context {
		return func() context.Context { return holdername.WithCaller(t.Context(), caller(credential, job)) }
	}

	for _, tc := range []struct {
		ctx                      func() context.Context
		name, subject, job, want string
	}{
		{as(identity.CredentialAccessToken, ""), "a person", "bob", "job-2", "bob"},
		{as(identity.CredentialJobToken, "job-1"), "a job token", "bob", "", holdername.Other},
		{as(identity.CredentialJobToken, "job-1"), "a job token and the lock of a job", "bob", "job-2", "job-2"},
		{as(identity.CredentialJobToken, "job-1"), "a job token and its own starter", "alice", "", holdername.Other},
		{as(identity.CredentialJobToken, ""), "only the credential of a job", "bob", "", holdername.Other},
		{as(identity.CredentialAccessToken, "job-1"), "only the ID of a job", "bob", "", holdername.Other},
		{t.Context, "no caller", "bob", "", holdername.Other},
		{as(identity.CredentialJobToken, "job-1"), "no holder", "", "job-2", ""},
	} {
		if got := holdername.Name(tc.ctx(), tc.subject, tc.job); got != tc.want {
			t.Errorf("%s: name = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestManualKeepsTheRefusal proves that the copy hides the holder, keeps the
// reason and leaves the refusal itself unchanged.
func TestManualKeepsTheRefusal(t *testing.T) {
	t.Parallel()

	var refused manuallock.LockedError

	refused.Lock.Holder = "bob"
	refused.Lock.Reason = "frozen"

	got := holdername.Manual(t.Context(), &refused)
	if got.Lock.Holder != holdername.Other || got.Lock.Reason != "frozen" {
		t.Errorf("lock = %+v, want the reason and no holder", got.Lock)
	}

	if refused.Lock.Holder != "bob" {
		t.Errorf("the refusal changed: holder = %q", refused.Lock.Holder)
	}

	if holdername.Manual(t.Context(), nil) != nil {
		t.Error("a nil refusal gave a refusal")
	}
}
