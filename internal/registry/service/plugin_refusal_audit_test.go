package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// refusalCase is one refusal of the plugin read path that no release is behind.
type refusalCase struct {
	name string
	// run sends the hostile input to the service and returns its error.
	run func(t *testing.T, e *dlEnv) error
	// wantErr is the error that the caller gets.
	wantErr error
	// scope is the audit scope of the entry.
	scope namespace.Name
	// reason is the fixed reason of the entry.
	reason  string
	subject string
	// hostile is a text of the request that the entry must not hold.
	hostile string
}

// resolveBy returns a refusal run that resolves the request for ns as c.
func resolveBy(c *service.Caller, ns namespace.Name) func(*testing.T, *dlEnv) error {
	return func(_ *testing.T, e *dlEnv) error {
		_, err := e.svc.ResolvePluginArchive(context.Background(), c, dlRequest(ns))

		return err
	}
}

// streamZeroRef returns a refusal run that streams the zero reference as c.
func streamZeroRef(c *service.Caller) func(*testing.T, *dlEnv) error {
	return func(_ *testing.T, e *dlEnv) error {
		_, err := e.svc.StreamPluginArchive(context.Background(), c, service.PluginRef{})

		return err
	}
}

// streamMisroutedRef streams a reference whose download is in acme and whose
// request names beta.
func streamMisroutedRef(t *testing.T, e *dlEnv) error {
	t.Helper()

	rel := dlSeed(t, e, registry.KindPlugin, []byte("bytes"))
	rec := namespaceOf(acme, e.ids[acme], e.now)

	ref, err := service.MisroutedPluginRef(rec, rel, dlRequest(acme), dlRequest(beta))
	if err != nil {
		return fmt.Errorf("build the reference: %w", err)
	}

	_, err = e.svc.StreamPluginArchive(context.Background(), e.caller, ref)

	return err
}

func refusalCases() []refusalCase {
	return []refusalCase{
		{
			name: "resolve: a name that ParseName refuses", run: resolveBy(callerOf(subject), "../Be ta"),
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "invalid-request",
			subject: subject, hostile: "Be ta",
		},
		{
			name: "resolve: an unknown namespace", run: resolveBy(callerOf(subject), "nowhere"),
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "not-found",
			subject: subject, hostile: "nowhere",
		},
		{
			name: "stream: a nil download record", run: streamZeroRef(callerOf(subject)),
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "not-found",
			subject: subject, hostile: "",
		},
		{
			name: "stream: a download record of another namespace", run: streamMisroutedRef,
			wantErr: registry.ErrNotFound, scope: acme, reason: "not-found", subject: subject, hostile: "",
		},
	}
}

// TestPluginRead_EarlyRefusalsWriteAuditEntry sends each refusal of the plugin
// read path that names no release straight to the service. Each writes one
// denied entry with a fixed reason, in the installation scope when no namespace
// record is known, and the entry holds no text of the request. It fails when
// the entry of a branch is removed.
func TestPluginRead_EarlyRefusalsWriteAuditEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range refusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)

			got := tc.run(t, e)
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("refusal = %v, want %v", got, tc.wantErr)
			}

			checkRefusalEntry(t, e, &tc)
		})
	}
}

// TestPluginRead_AnonymousCallerWritesNoEntry sends a nil caller and a caller
// with no subject straight to the plugin read path. Each gets the denial
// identity.ErrUnauthenticated and writes no entry in any scope: the route
// refuses such a request with 401 first, so an entry from the service would let
// an unauthenticated caller grow the audit log. It fails when c.check() is
// removed (the nil caller panics, the caller with no subject reaches the
// store).
func TestPluginRead_AnonymousCallerWritesNoEntry(t *testing.T) {
	t.Parallel()

	runs := map[string]func(*testing.T, *dlEnv) error{
		"resolve: nil caller":             resolveBy(nil, acme),
		"resolve: caller with no subject": resolveBy(callerOf(""), acme),
		"stream: nil caller":              streamZeroRef(nil),
		"stream: caller with no subject":  streamZeroRef(callerOf("")),
	}

	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)
			dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

			if got := run(t, e); !errors.Is(got, identity.ErrUnauthenticated) {
				t.Fatalf("refusal = %v, want ErrUnauthenticated", got)
			}

			if n, m := len(dlEntries(e)), len(e.aud.serverEntries()); n != 0 || m != 0 {
				t.Fatalf("entries in the namespace = %d, in the installation scope = %d, want 0 and 0", n, m)
			}

			if n := e.store.gets.Load(); n != 0 {
				t.Fatalf("store reads = %d, want 0", n)
			}
		})
	}
}

// checkRefusalEntry checks that the refusal wrote exactly one entry, in the
// scope of tc, and none in the other scope.
func checkRefusalEntry(t *testing.T, e *dlEnv, tc *refusalCase) {
	t.Helper()

	var got, other []audit.Entry

	if tc.scope == audit.ServerScope {
		got, other = e.aud.serverEntries(), dlEntries(e)
	} else {
		got, other = dlEntries(e), e.aud.serverEntries()
	}

	if len(got) != 1 || len(other) != 0 {
		t.Fatalf("entries in %s = %d, in the other scope = %d, want 1 and 0", tc.scope, len(got), len(other))
	}

	en := got[0]
	if en.Outcome != audit.OutcomeDenied || en.Reason != tc.reason || en.Subject != tc.subject ||
		en.Namespace != tc.scope || en.Action != string(identity.ActionRegistryRead) {
		t.Fatalf("entry = %+v, want a denied read by %s in %s with the reason %q", en, tc.subject, tc.scope, tc.reason)
	}

	if tc.hostile != "" && strings.Contains(fmt.Sprintf("%+v", en), tc.hostile) {
		t.Fatalf("the entry holds the text %q of the request: %+v", tc.hostile, en)
	}
}
