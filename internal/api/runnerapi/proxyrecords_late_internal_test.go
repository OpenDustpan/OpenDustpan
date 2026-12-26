package runnerapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// endedSessions knows one proxy session, whose phase ended.
type endedSessions struct{ runner.SessionStore }

func (endedSessions) Session(context.Context, string) (runner.Session, error) {
	return runner.Session{}, runner.ErrClaimLost
}

func (endedSessions) LateProxySession(_ context.Context, id string) (runner.LateSession, error) {
	var late runner.LateSession

	late.Session.ID, late.Session.Kind, late.Session.Runner, late.Job = id, runner.SessionKindProxy, "rnr-1", "job-1"

	return late, nil
}

// TestLookupSessionGivesTheLateSessionToOneRoute asks for the ended session on each route,
// with no help from the later checks of a route.
//
// Guard under test: the path in lookupSession.
func TestLookupSessionGivesTheLateSessionToOneRoute(t *testing.T) {
	t.Parallel()

	h := new(Handler)
	h.handoffs = endedSessions{SessionStore: nil}

	for _, path := range []string{
		protocol.PathProxyRecords, protocol.PathProxyUpstreamCredential, protocol.PathSessionRenew,
		protocol.PathSessionCredentials, protocol.PathSessionFinish, protocol.PathSessionStepEnd, "",
	} {
		var rt Route

		rt.Path = path

		_, late, err := h.lookupSession(t.Context(), rt, "rps-1")
		if want := path == protocol.PathProxyRecords; (late != nil) != want || (err == nil) != want {
			t.Errorf("%q: late session %v with the error %v, want a session %t", path, late, err, want)
		}
	}
}

// endedOperations has no operation: its claim ended.
type endedOperations struct{ durable.Store }

func (endedOperations) Get(context.Context, durable.ID) (durable.Operation, error) {
	return durable.Operation{}, durable.ErrNotFound
}

// oneMember, onePool and homeNamespaces give the runner of a late session.
type (
	oneMember      struct{ runner.MemberStore }
	onePool        struct{ runner.PoolStore }
	homeNamespaces struct {
		namespace.Store

		home namespace.InstallationName
	}
)

func (oneMember) Runner(context.Context, string) (runner.Runner, error) {
	var rn runner.Runner

	rn.Namespace = "acme"

	return rn, nil
}

func (onePool) Pool(context.Context, string) (runner.Pool, error) {
	var p runner.Pool

	return p, nil
}

func (n homeNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	var ns namespace.Namespace

	ns.Name, ns.PrimaryInstallation = name, n.home

	return ns, nil
}

// TestRecordsPhaseOfALateSession checks a phase that ends between the check of the
// session and the write, a session with no job, and a namespace that takes no write.
//
// Guards under test: the second lookup in recordsPhase, and the job and the fence in
// latePhaseOf.
func TestRecordsPhaseOfALateSession(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		mod  func(late *runner.LateSession)
		home namespace.InstallationName
		want error
	}{
		"the phase ended after the session check": {nil, "here", nil},
		"a session with a job":                    {func(*runner.LateSession) {}, "here", nil},
		"a session with no job":                   {func(l *runner.LateSession) { l.Job = "" }, "here", runner.ErrClaimLost},
		"a namespace of another installation":     {func(*runner.LateSession) {}, "there", namespace.ErrNotHome},
	} {
		h, c := bareCall(runner.SessionKindProxy)
		h.handoffs, h.operations = endedSessions{SessionStore: nil}, endedOperations{Store: nil}
		h.members, h.pools = oneMember{MemberStore: nil}, onePool{PoolStore: nil}

		service, err := namespace.NewService(namespace.Config{
			Store: homeNamespaces{Store: nil, home: tt.home}, Now: nil, Installation: "here",
		})
		if err != nil {
			t.Fatal(err)
		}

		h.namespaces = service

		if tt.mod != nil {
			late, lateErr := endedSessions{SessionStore: nil}.LateProxySession(t.Context(), "rps-1")
			if lateErr != nil {
				t.Fatal(lateErr)
			}

			tt.mod(&late)
			c.late = &late
		}

		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

		sp, late, err := h.recordsPhase(r, c)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) || !late {
			t.Errorf("%s: recordsPhase = %v, late %t, want %v", name, err, late, tt.want)
		}

		if err == nil && sp.claim.Job != "job-1" {
			t.Errorf("%s: claim = %+v, want the job of the session", name, sp.claim)
		}
	}
}
