package tfe_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func heldWriteError() error {
	return fmt.Errorf("private: %w: %w", workspace.ErrLocked, &changehold.HeldError{
		Noun: "Workspace", Name: "web", Namespace: "acme", UnitID: "ws-test123", Job: "job-hidden", Running: false,
	})
}

func TestChangeHoldLockDetail(t *testing.T) {
	t.Parallel()
	for _, deny := range []bool{false, true} {
		ws := newFlipWorkspaces(func(int) bool { return false }, heldWriteError())
		h := newWriteHandlerWithAuthz(
			t,
			ws,
			selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionJobRead: deny}},
		)
		detail := lockErrorDetail(t, h, "/api/v2/workspaces/ws-test123/actions/lock")
		if strings.Contains(detail, "job-hidden") == deny || strings.Contains(detail, "private") ||
			!strings.Contains(detail, "opendustpan units release-hold --namespace acme ws-test123 --reason TEXT") {
			t.Fatalf("deny job read %t, lock detail %q", deny, detail)
		}
	}
}

func TestChangeHoldStateDetail(t *testing.T) {
	t.Parallel()
	h := newRefusingHandler(t, heldWriteError(), heldWriteError(), newTestAudit(), slog.DiscardHandler)
	rec := httptest.NewRecorder()
	h.ServeHTTP(
		rec,
		createStateRequest(t, "/api/v2/workspaces/ws-test123/state-versions", stateCreateBody(1, stateCreateOutputs())),
	)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "job-hidden") ||
		!strings.Contains(body, "release-hold --namespace acme ws-test123") ||
		strings.Contains(body, "private") {
		t.Fatalf("declare: %d %s", rec.Code, body)
	}
	rec = putDeniedUpload(t, h)
	body = rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "change hold") ||
		strings.Contains(body, "job-hidden") ||
		strings.Contains(body, "ws-test123") ||
		strings.Contains(body, "private") {
		t.Fatalf("upload: %d %s", rec.Code, body)
	}
}
