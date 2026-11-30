package service_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

// scopeCase is one refusal of PublishPlugin and the scope of its audit entry.
type scopeCase struct {
	name string
	// caller is the intruder, who lacks the publish action, or the allowed caller.
	denied bool
	// mutate breaks the request or the set after the files are staged.
	mutate func(t *testing.T, e *dlEnv, sg pgpfixture.Signer) service.PluginPublishRequest
	want   error
	reason string
	// inNamespace is true when the entry belongs in the audit log of the
	// namespace, and false when it belongs in the installation scope.
	inNamespace bool
}

func scopeCases() []scopeCase {
	valid := func(t *testing.T, e *dlEnv, sg pgpfixture.Signer) service.PluginPublishRequest {
		t.Helper()

		return pubStage(t, e.env, pubBuildSet(t, sg, pubLinux))
	}

	return []scopeCase{
		{
			name: "a caller without the publish action", denied: true, mutate: valid,
			want: identity.ErrDenied, reason: "publish-denied", inNamespace: false,
		},
		{
			name: "a caller with the action and a bad request", denied: false,
			mutate: func(t *testing.T, e *dlEnv, sg pgpfixture.Signer) service.PluginPublishRequest {
				t.Helper()

				req := valid(t, e, sg)
				req.Version = "../1.0.0"

				return req
			},
			want: registry.ErrInvalid, reason: "request", inNamespace: true,
		},
		{
			name: "a caller with the action and an archive that is not a gzip tar stream", denied: false,
			mutate: func(t *testing.T, e *dlEnv, sg pgpfixture.Signer) service.PluginPublishRequest {
				t.Helper()

				return pubStage(t, e.env, pubSetWithArchive(t, sg, []byte("not a gzip stream")))
			},
			want: registry.ErrBadArchive, reason: "archive", inNamespace: true,
		},
		{
			name: "a caller with the action and a signature of an untrusted key", denied: false,
			mutate: func(t *testing.T, e *dlEnv, _ pgpfixture.Signer) service.PluginPublishRequest {
				t.Helper()

				s := pubBuildSet(t, newSigner(t), pubLinux)

				return pubStage(t, e.env, s)
			},
			want: registry.ErrUntrustedKey, reason: "signature", inNamespace: true,
		},
	}
}

// TestPluginPublish_DeniedCallerWritesNoNamespaceEntry checks the audit scope
// of each refusal of PublishPlugin. A caller that lacks the publish action
// writes no entry in the audit log of the namespace and one denied entry in the
// installation scope. A caller that holds the action and fails a later check
// writes one denied entry in the audit log of the namespace, and none in the
// installation scope. Each case fails when its scope choice is swapped.
func TestPluginPublish_DeniedCallerWritesNoNamespaceEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range scopeCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := dlNewAuthz(t, nil, testAuthz{deny: map[string]bool{intruder: true}})
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := tc.mutate(t, e, sg)

			c := e.caller
			if tc.denied {
				c = callerOf(intruder)
			}

			_, err := e.svc.PublishPlugin(context.Background(), c, req)
			if !errors.Is(err, tc.want) {
				t.Fatalf("PublishPlugin = %v, want %v", err, tc.want)
			}

			ns, server := auditEntries(e.env), e.aud.serverEntries()
			if tc.inNamespace {
				checkScopeEntry(t, ns, server, c.Principal.Subject, tc.reason)

				return
			}

			checkScopeEntry(t, server, ns, c.Principal.Subject, tc.reason)
		})
	}
}

// checkScopeEntry checks that got holds exactly one denied publish entry of
// subject with the reason, and that other holds none.
func checkScopeEntry(t *testing.T, got, other []audit.Entry, subject, reason string) {
	t.Helper()

	if len(got) != 1 || len(other) != 0 {
		t.Fatalf("entries in the right scope = %d, in the other scope = %d, want 1 and 0", len(got), len(other))
	}

	en := got[0]
	if en.Outcome != audit.OutcomeDenied || en.Reason != reason || en.Subject != subject ||
		en.Action != string(identity.ActionRegistryPublish) {
		t.Fatalf("entry = %+v, want a denied publish by %s with the reason %q", en, subject, reason)
	}
}
