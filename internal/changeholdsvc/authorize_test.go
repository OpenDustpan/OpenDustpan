package changeholdsvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.uber.org/goleak"

	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type logStore struct {
	audit.Store

	fence   namespace.Fence
	entries []audit.Entry
	err     error
}

func (l *logStore) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		return e, err
	}

	l.fence = fence
	l.entries = append(l.entries, e)

	return e, l.err
}

func target(t *testing.T) (identity.Object, namespace.Fence) {
	t.Helper()

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 7}
	unit, err := identity.UnitObject(workspace.InventoryTool, fence.Namespace, "network")
	if err != nil {
		t.Fatal(err)
	}

	return unit.WithUnitID("ws-1"), fence
}

func TestReleaseRefusesEvenAnAdministrator(t *testing.T) {
	t.Parallel()
	unit, fence := target(t)
	var admin identity.Principal
	admin.Subject, admin.TokenID, admin.Admin = "user:al", "tok-1", true
	var args audit.OriginArgs
	args.Run = "run-1"
	origin, err := audit.NewOrigin(args)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		kind       identity.Kind
		credential identity.Credential
		job        string
		channel    audit.Channel
		origin     *audit.Origin
	}{
		{"service", identity.KindService, identity.CredentialAccessToken, "", audit.ChannelAPI, nil},
		{"workload", identity.KindWorkload, identity.CredentialTrustToken, "", audit.ChannelAPI, nil},
		{"agent", identity.KindAgent, identity.CredentialAccessToken, "", audit.ChannelAPI, nil},
		{"job", identity.KindPerson, identity.CredentialJobToken, "job-a", audit.ChannelAPI, nil},
		{"job credential only", identity.KindPerson, identity.CredentialJobToken, "", audit.ChannelAPI, nil},
		{"job ID only", identity.KindPerson, identity.CredentialSession, "job-a", audit.ChannelConsole, nil},
		{"trust token", identity.KindPerson, identity.CredentialTrustToken, "", audit.ChannelAPI, nil},
		{"unknown credential", identity.KindPerson, "future", "", audit.ChannelAPI, nil},
		{"unknown kind", "", "", "", audit.ChannelAPI, nil},
		{"agent channel", identity.KindPerson, "", "", audit.ChannelAgent, nil},
		{"outside agent", identity.KindPerson, "", "", audit.ChannelMCP, nil},
		{"proxy", identity.KindPerson, "", "", audit.ChannelMCPProxy, nil},
		{"agent run", identity.KindPerson, "", "", audit.ChannelAPI, origin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var log logStore
			g := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: &log}
			p := admin
			p.Kind, p.Credential, p.JobID = tc.kind, tc.credential, tc.job
			var by audit.Entry
			by.RequestID, by.Channel, by.Origin = "req-1", tc.channel, tc.origin
			by.Subject, by.Action, by.ObjectID, by.Reason = "wrong", "wrong", "wrong", "untrusted"

			if err := g.Authorize(t.Context(), p, unit, fence, by); !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("release check: %v", err)
			}
			if len(log.entries) != 1 || log.fence != fence {
				t.Fatalf("denials = %d, fence = %v", len(log.entries), log.fence)
			}
			e := log.entries[0]
			checkDeniedActor(t, &e, p, &by)
			if e.Action != string(identity.ActionUnitWriteForced) || e.ObjectID != unit.UnitID() ||
				e.Object != unit.String() || e.Namespace != fence.Namespace {
				t.Errorf("incorrect target: %+v", e)
			}
		})
	}
}

func checkDeniedActor(t *testing.T, e *audit.Entry, p identity.Principal, by *audit.Entry) {
	t.Helper()
	if e.Outcome != audit.OutcomeDenied || e.Subject != p.Subject || e.TokenID != p.TokenID ||
		e.PrincipalKind != string(p.Kind) || e.JobID != p.JobID ||
		e.Channel != by.Channel || e.RequestID != by.RequestID || e.Origin != by.Origin || e.Reason == by.Reason {
		t.Errorf("incorrect denial: %+v", e)
	}
}

type grant struct {
	identity.AdminOnly

	unit   identity.Object
	action identity.Action
}

func (g grant) Authorize(_ context.Context, p identity.Principal, action identity.Action, unit identity.Object) error {
	if unit == g.unit && action == g.action && p.Subject == "user:al" {
		return nil
	}

	return identity.ErrDenied
}

func TestReleaseRequiresForcedWriteOnResolvedUnit(t *testing.T) {
	t.Parallel()
	unit, fence := target(t)
	var p identity.Principal
	p.Subject, p.Kind = "user:al", identity.KindPerson
	var by audit.Entry
	var log logStore
	g := changeholdsvc.ReleaseGuard{
		Authorizer: grant{identity.AdminOnly{}, unit, identity.ActionUnitWriteForced},
		Audit:      &log,
	}
	for _, c := range []identity.Credential{"", identity.CredentialSession, identity.CredentialAccessToken} {
		p.Credential = c
		if err := g.Authorize(t.Context(), p, unit, fence, by); err != nil {
			t.Fatalf("person with %q: %v", c, err)
		}
	}
	if len(log.entries) != 0 {
		t.Fatal("authorization alone recorded a success")
	}

	if err := g.Authorize(t.Context(), p, unit.WithUnitID("ws-other"), fence, by); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("different unit: %v", err)
	}
	g.Authorizer = grant{identity.AdminOnly{}, unit, identity.ActionUnitManage}
	log.err = namespace.ErrFenced
	err := g.Authorize(t.Context(), p, unit, fence, by)
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("manage only with audit failure: %v", err)
	}
	if len(log.entries) != 2 || log.entries[1].Outcome != audit.OutcomeDenied {
		t.Fatalf("expected two denials, got %v", log.entries)
	}
}

func TestReleaseNeedsCallerUnitAndAudit(t *testing.T) {
	t.Parallel()
	unit, fence := target(t)
	var p identity.Principal
	p.Kind, p.Admin = identity.KindPerson, true
	var by audit.Entry
	var log logStore
	g := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: &log}
	if err := g.Authorize(t.Context(), p, unit, fence, by); !errors.Is(err, identity.ErrUnauthenticated) {
		t.Fatalf("missing subject: %v", err)
	}

	p.Subject = "user:al"
	for _, obj := range []identity.Object{unit.WithUnitID(""), identity.NamespaceObject(fence.Namespace)} {
		if err := g.Authorize(t.Context(), p, obj, fence, by); !errors.Is(err, identity.ErrInvalidObject) {
			t.Fatalf("unresolved unit: %v", err)
		}
	}
	other := fence
	other.Namespace = "other"
	if err := g.Authorize(t.Context(), p, unit, other, by); !errors.Is(err, identity.ErrInvalidObject) {
		t.Fatalf("wrong fence: %v", err)
	}
	g.Audit = nil
	if err := g.Authorize(t.Context(), p, unit, fence, by); !errors.Is(err, changeholdsvc.ErrMissingDependency) {
		t.Fatalf("missing audit store: %v", err)
	}
}

// agentContext supplies an agent channel at the point of use. WithChannel
// itself normalizes everything but the console to API today.
type agentContext audit.Channel

func (agentContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (agentContext) Done() <-chan struct{}       { return nil }
func (agentContext) Err() error                  { return nil }
func (c agentContext) Value(any) any             { return audit.Channel(c) }

func TestAgentContextCannotBeMaskedByEntry(t *testing.T) {
	t.Parallel()
	unit, fence := target(t)
	var p identity.Principal
	p.Subject, p.Kind, p.Admin = "user:al", identity.KindPerson, true
	for _, channel := range []audit.Channel{audit.ChannelAgent, audit.ChannelMCP, audit.ChannelMCPProxy} {
		ctx := agentContext(channel)
		for _, supplied := range []audit.Channel{"", audit.ChannelAPI, audit.ChannelConsole} {
			var by audit.Entry
			by.Channel = supplied
			var log logStore
			g := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: &log}
			err := g.Authorize(ctx, p, unit, fence, by)
			if !errors.Is(err, identity.ErrDenied) || len(log.entries) != 1 || log.entries[0].Channel != channel {
				t.Fatalf("context %q and entry %q: error %v and entries %v", channel, supplied, err, log.entries)
			}
		}
	}
}
