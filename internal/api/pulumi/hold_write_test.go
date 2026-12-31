//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package pulumi_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestHeldStackWrites(t *testing.T) {
	t.Parallel()
	authz := allowAll()
	authz.deny[identity.ActionJobRead] = true
	held := &changehold.HeldError{
		Noun:      "Stack",
		Namespace: "acme",
		Name:      "web/prod",
		UnitID:    "stk-1",
		Job:       "job-private",
		Running:   false,
	}
	refusal := fmt.Errorf("private store detail: %w: %w", stack.ErrUpdateConflict, held)
	f := newUpdateFixture(t, authz)
	u, err := f.updates.Create(
		t.Context(),
		f.ref,
		stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: ""},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.mem.startFailure = refusal
	status, body := f.doUpdate(t, accessRequest(http.MethodPost, mintedPaths(u.ID).Start, `{}`))
	checkHeldStackWrite(t, status, body)

	for _, suffix := range []string{"", "?force=true"} {
		handler, _, _ := buildDeleteHandler(t, deleteFixtureOptions{
			sources: nil, deleteErr: refusal, audit: nil, state: nil, logs: io.Discard, authz: authz,
		})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod"+suffix))
		checkHeldStackWrite(t, rec.Code, rec.Body.String())
	}
}

func checkHeldStackWrite(t *testing.T, status int, body string) {
	t.Helper()
	const command = "opendustpan units release-hold --namespace acme stk-1 --reason TEXT"
	if status != http.StatusConflict || !strings.Contains(body, command) || strings.Contains(body, "private") ||
		strings.Contains(body, "pulumi cancel") {
		t.Errorf("held write answered %d %q, want 409 with the release command and no private detail", status, body)
	}
}

// A running job needs time, and an invalid target must never be copied into
// a shell command. Neither case should suggest cancel or release.
func TestHeldStackWithoutReleaseCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		unit    string
		running bool
		want    string
	}{
		{"stk-1", true, "Wait for it to end"},
		{"stk-1; private", false, "open change hold"},
		{"--yes", false, "open change hold"},
	} {
		held := &changehold.HeldError{
			Noun:      "Stack",
			Namespace: "acme",
			Name:      "web/prod",
			UnitID:    tc.unit,
			Job:       "job-private",
			Running:   tc.running,
		}
		handler, _, _ := newDeleteHandler(t, fmt.Errorf("%w: %w", stack.ErrUpdateConflict, held))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, deleteRequest(t, "/api/stacks/acme/web/prod"))
		body := rec.Body.String()
		if rec.Code != http.StatusConflict || !strings.Contains(body, tc.want) || strings.Contains(body, "private") ||
			strings.Contains(body, "release-hold") ||
			strings.Contains(body, "pulumi cancel") {
			t.Errorf("held write answered %d %q, want %q without a command or private detail", rec.Code, body, tc.want)
		}
	}
}
