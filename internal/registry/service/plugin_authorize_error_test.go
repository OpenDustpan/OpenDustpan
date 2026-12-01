package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

var (
	// errBoom is an authorizer error with a plain text.
	errBoom = errors.New("boom")
	// errPolicyHost is an authorizer error whose text names a store and a host.
	errPolicyHost = errors.New("dial tcp pg-7.internal:5432: policy store refused")
)

// errAuthz is an authorizer that fails with err for the principal that fails,
// and allows every other principal.
type errAuthz struct {
	fails string
	err   error
}

func (a errAuthz) Authorize(_ context.Context, p identity.Principal, _ identity.Action, _ identity.Object) error {
	if p.Subject == a.fails {
		return a.err
	}

	return nil
}

// TestPluginRead_AuthorizerErrorIsNotReturned checks that an authorizer error
// that is not a denial gives registry.ErrAuthorizeFailed in the resolve and in
// the stream of a plugin read: the text of the cause is in no returned error,
// the cause is in the log of the injected logger, and the audit entry has the
// outcome failure with the reason class authorize-failed. It fails when
// authorizePluginRead returns the cause.
func TestPluginRead_AuthorizerErrorIsNotReturned(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		cause error
		text  string
	}{
		{"plain error", errBoom, "boom"},
		{"error that names a store and a host", errPolicyHost, "pg-7.internal"},
	}

	for _, tt := range tests {
		for _, stage := range []string{"resolve", "stream"} {
			t.Run(tt.name+" at "+stage, func(t *testing.T) {
				t.Parallel()

				checkAuthorizerError(t, tt.cause, tt.text, stage)
			})
		}
	}
}

// checkAuthorizerError makes the authorizer fail with cause for the intruder,
// refuses a read at stage, and checks the error, the log and the entry.
func checkAuthorizerError(t *testing.T, cause error, text, stage string) {
	t.Helper()

	e := dlNewAuthz(t, nil, errAuthz{fails: intruder, err: cause})
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	got := refusedRead(t, e, stage)
	if !errors.Is(got, registry.ErrAuthorizeFailed) || errors.Is(got, cause) || strings.Contains(got.Error(), text) {
		t.Fatalf("%s = %v, want registry.ErrAuthorizeFailed with no text of the cause", stage, got)
	}

	if !strings.Contains(e.logs.String(), text) {
		t.Fatalf("the log of the service lacks the cause %q: %s", text, e.logs.String())
	}

	en := serverOnlyEntry(t, e)
	if en.Outcome != audit.OutcomeFailure || en.Reason != "authorize-failed" ||
		en.Subject != intruder || en.Action != string(identity.ActionRegistryRead) ||
		strings.Contains(entryText(en), text) {
		t.Fatalf("entry = %+v, want a failure entry of %s with the reason authorize-failed", en, intruder)
	}
}

// refusedRead runs the resolve or the stream of the plugin read as the intruder,
// whose authorizer call fails, and returns the error. The stream uses a
// reference that the allowed caller resolved.
func refusedRead(t *testing.T, e *dlEnv, stage string) error {
	t.Helper()

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve by the allowed caller: %v", err)
	}

	if stage == "resolve" {
		_, err = e.svc.ResolvePluginArchive(context.Background(), callerOf(intruder), dlRequest(acme))

		return err
	}

	arch, err := e.svc.StreamPluginArchive(context.Background(), callerOf(intruder), ref)
	dlNoBytes(t, arch)

	return err
}

// entryText returns the text of every field of e.
func entryText(e audit.Entry) string {
	var b strings.Builder

	b.WriteString(e.Reason + " " + e.Subject + " " + e.Action + " " + e.Version)

	for _, c := range e.Changes {
		b.WriteString(" " + c.Key + " " + c.New)
	}

	return b.String()
}

// serverOnlyEntry returns the one entry of the installation scope, and fails
// when the audit log of a namespace holds an entry: a caller whose read action
// is not proven writes nothing there.
func serverOnlyEntry(t *testing.T, e *dlEnv) audit.Entry {
	t.Helper()

	if got := dlEntries(e); len(got) != 0 {
		t.Fatalf("entries in the namespace = %d (%+v), want 0", len(got), got)
	}

	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d (%+v), want 1", len(got), got)
	}

	return got[0]
}
