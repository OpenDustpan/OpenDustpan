package outputsharesvc_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func readRecorder(t *testing.T, rig *checkerRig) *refusal.Recorder {
	t.Helper()
	r, err := refusal.New(nil, rig.audit, rig.ns, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func deniedReadContext(t *testing.T, rec *refusal.Recorder, addr, agent, id string) context.Context {
	t.Helper()
	ctx := requestid.WithContext(t.Context(), id)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/outputs?value=hidden", http.NoBody)
	req.Header.Set("X-Forwarded-For", "192.0.2.221")
	req.Header.Set("User-Agent", agent)
	req.RemoteAddr = addr
	return rec.WithOutputRead(ctx, req)
}

func encryptedReadRig(t *testing.T) *checkerRig {
	t.Helper()
	rig := newCheckerRig(t)
	rig.states.state.ClientEncrypted = true
	rig.authz.errs[identity.ActionUnitRead] = identity.ErrDenied
	return rig
}

func TestDenialEntryHasRequestFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, addr, agent, id, ip string }{
		{"observed", "192.0.2.18:9001", "test reader", "request-a", "192.0.2.18"},
		{"empty", "", "", "", ""},
		{"long agent", "[2001:db8::1]:4000", strings.Repeat("x", audit.MaxUserAgentLen+100), "request-b", "2001:db8::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := encryptedReadRig(t)
			ctx := deniedReadContext(t, readRecorder(t, rig), tc.addr, tc.agent, tc.id)
			_, err := rig.checker.CheckRead(ctx, new(personRequest(latestID, false)))
			wantDenial(t, err, outputshare.CheckClientEncrypted, outputshare.ErrClientEncrypted)
			checkReadEntry(t, rig, tc.ip, tc.agent, tc.id)
			f := newJobReadFixture(t)
			f.rules.missing = true
			ctx = deniedReadContext(t, readRecorder(t, f.checkerRig), tc.addr, tc.agent, tc.id)
			_, err = f.checker.CheckRead(ctx, &f.request)
			wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
			checkReadEntry(t, f.checkerRig, tc.ip, tc.agent, tc.id)
		})
	}
}

func checkReadEntry(t *testing.T, rig *checkerRig, ip, agent, id string) {
	t.Helper()
	if len(rig.audit.entries) != 1 {
		t.Fatalf("entries = %v", rig.audit.entries)
	}
	e := &rig.audit.entries[0]
	if e.SourceIP != ip || e.RequestID != id || e.Subject != "alice" || e.ObjectID != "ws-1" ||
		e.Outcome != audit.OutcomeDenied ||
		strings.Contains(e.Reason, "hidden") {
		t.Fatalf("denial = %+v", e)
	}
	checkReadAgent(t, agent, e.UserAgent)
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
}

func checkReadAgent(t *testing.T, agent, stored string) {
	t.Helper()
	if len(agent) <= audit.MaxUserAgentLen && stored != agent {
		t.Fatalf("user agent = %q", stored)
	}
	if len(agent) > audit.MaxUserAgentLen && (stored == "" || len(stored) > audit.MaxUserAgentLen) {
		t.Fatalf("user agent length = %d", len(stored))
	}
}
