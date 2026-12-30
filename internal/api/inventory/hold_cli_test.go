package inventory_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

const cliReason = "private operator explanation"

type holdCLIAuth struct {
	kind identity.Kind
}

func holdCLIToken() string { return accesstoken.SecretPrefix + strings.Repeat("x", 43) }

func (a holdCLIAuth) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	var p identity.Principal
	if token != holdCLIToken() {
		return p, identity.ErrUnauthenticated
	}
	p.Kind, p.Subject, p.TokenID, p.Credential = a.kind, "tester", "key-1", identity.CredentialAccessToken
	return p, nil
}

type holdCLITransaction struct {
	calls int
	input *changehold.Release
	err   error
}

func (tx *holdCLITransaction) ReleaseChangeHolds(_ context.Context, in *changehold.Release) error {
	tx.calls++
	tx.input = in
	return tx.err
}

type holdCLIUse struct {
	name                            string
	kind                            identity.Kind
	answer                          string
	result                          error
	previews, transactions, denials int
}

func TestHoldReleaseFromCLI(t *testing.T) {
	t.Setenv("DUSTPAN_ALLOW_TLS12", "false")
	for _, tc := range []holdCLIUse{
		{"confirmed", identity.KindPerson, "yes\n", nil, 1, 1, 0},
		{"canceled", identity.KindPerson, "no\n", nil, 1, 0, 0},
		{"changed", identity.KindPerson, "yes\n", changehold.ErrChanged, 1, 1, 1},
		{"agent", identity.KindAgent, "yes\n", nil, 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", holdCLIToken())
			tc.check(t)
		})
	}
}

// Only the test mux binds the routes. The CLI must speak the real preview
// and release formats, including the target and the displayed job IDs.
func (tc holdCLIUse) check(t *testing.T) {
	t.Helper()
	log := newTestAudit()
	h := newReleaseHandlerWithAuth(t, wrongIDReader{Reader: nil, row: releaseUnit()}, "", log, holdAccess{
		auth: holdCLIAuth{tc.kind}, guard: stategate.Off("the test keeps no gates"),
	})
	var store previewStore
	var tx holdCLITransaction
	tx.err = tc.result
	svc := changeholdsvc.Service{
		Guard:    changeholdsvc.ReleaseGuard{Authorizer: releasePolicy{identity.AdminOnly{}, ""}, Audit: log},
		Releaser: &tx,
	}
	const path = "/api/dustpan/v1/namespaces/{namespace}/units/{unitID}/change-hold"
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path, h.HoldPreviewHandler(&store, log))
	mux.HandleFunc("POST "+path+"/release", h.HoldReleaseHandler(svc))
	srv := httptest.NewServer(mux)
	args := []string{"--server", srv.URL, "--namespace", "acme", "ws-1", "--reason", cliReason}
	var out, diagnostic strings.Builder
	err := cli.ReleaseHold(strings.NewReader(tc.answer))(t.Context(), args, &out, &diagnostic)
	srv.Close()
	tc.checkReport(t, out.String(), diagnostic.String(), err)
	if store.calls != tc.previews || tx.calls != tc.transactions || len(log.entries) != tc.denials {
		t.Fatalf("previews %d, transactions %d, denials %d", store.calls, tx.calls, len(log.entries))
	}
	for i := range log.entries {
		e := &log.entries[i]
		if e.Outcome != audit.OutcomeDenied || strings.Contains(e.Reason, cliReason) ||
			strings.Contains(e.Reason, holdCLIToken()) {
			t.Fatal("wrong or unsafe denial audit")
		}
	}
	if tc.transactions != 0 {
		checkHoldTransaction(t, tx.input)
	}
}

func (tc holdCLIUse) checkReport(t *testing.T, out, diagnostic string, err error) {
	t.Helper()
	text := out + diagnostic + fmt.Sprint(err)
	if (err == nil) != (tc.transactions == 1 && tc.result == nil) || strings.Contains(text, holdCLIToken()) ||
		strings.Contains(text, cliReason) || strings.Contains(text, "job-private") != (tc.previews == 1) {
		t.Fatal("unexpected command result or disclosure")
	}
	if tc.previews == 1 && (!strings.Contains(out, "Type yes") || !strings.Contains(out, "restored")) {
		t.Fatal("missing confirmation or opening reason")
	}
}

func checkHoldTransaction(t *testing.T, in *changehold.Release) {
	t.Helper()
	if in == nil || in.Unit.UnitID() != "ws-1" || in.Fence.Namespace != "acme" || in.Request.Reason != cliReason ||
		!slices.Equal(in.Request.Jobs, []string{"job-private"}) || in.Principal.Subject != "tester" ||
		in.Principal.Kind != identity.KindPerson || in.Principal.TokenID != "key-1" {
		t.Fatal("transaction did not receive the confirmed job, unit, reason and person")
	}
}
