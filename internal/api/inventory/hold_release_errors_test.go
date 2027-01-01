package inventory_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func holdFailure(t *testing.T, err error, status int) string {
	t.Helper()

	rec := httptest.NewRecorder()
	writer := apiinventory.HoldReleaseErrors(slog.New(slog.DiscardHandler))
	writer.Write(t.Context(), rec, fmt.Errorf("private wrap: %w", err))
	body := rec.Body.String()
	if rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(body, "private") {
		t.Fatalf("release returned %d and %s", rec.Code, body)
	}

	return body
}

func TestHoldReleaseHidesUnreadableUnits(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("tofu", "acme", "private-unit")
	if err != nil {
		t.Fatal(err)
	}
	read := &identity.DeniedError{Subject: "private-who", Action: identity.ActionUnitRead, Object: unit}
	nsRead := &identity.DeniedError{
		Subject: "private-who",
		Action:  identity.ActionNamespaceRead,
		Object:  identity.NamespaceObject("acme"),
	}
	want := holdFailure(t, coreinventory.ErrUnitNotFound, 404)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, 404, []byte(want), code(errcode.LockTargetNotFound))
	for _, e := range []error{
		read, nsRead, manuallock.ErrTargetNotFound, namespace.ErrNotFound, workspace.ErrNotFound,
		stack.ErrNotFound, errors.Join(read, changehold.ErrJobRuns), errors.Join(read, changehold.ErrInUse),
	} {
		if got := holdFailure(t, e, 404); got != want {
			t.Fatalf("different answers for a missing and a hidden unit: %s vs %s", got, want)
		}
	}

	denied := &identity.DeniedError{Subject: "private-who", Action: identity.ActionUnitWriteForced, Object: unit}
	body := holdFailure(t, errors.Join(denied, changehold.ErrJobRuns), 403)
	if !strings.Contains(body, errcode.AccessDenied) || strings.Contains(body, "cancel") {
		t.Fatalf("denial exposed a running job: %s", body)
	}
}

func TestHoldReleaseErrorCodes(t *testing.T) {
	t.Parallel()

	const holder = "user:al"
	inUse := errcodetest.Want{Code: errcode.ChangeHoldInUse, Args: map[string]any{"holder": holder}, RequestBody: nil}
	large := errcodetest.Want{
		Code:        errcode.RequestBodyTooLarge,
		Args:        map[string]any{"maxBytes": 123},
		RequestBody: nil,
	}
	claim := &changehold.ClaimInUseError{Principal: holder, Claim: "private-claim", Job: "private-job"}
	var lock workspace.Lock
	lock.Holder, lock.TokenID, lock.Reason = holder, "private-token", "private-reason"
	locked := &workspace.LockRefusedError{Lock: lock, Err: workspace.ErrLockedByOther}
	bad := &changehold.ClaimInUseError{Principal: "private\nname", Claim: "c", Job: ""}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		want   errcodetest.Want
		text   string
	}{
		{"body", changehold.ErrInvalidRelease, 400, code(errcode.RequestBodyInvalid), "reason"},
		{"large", errors.Join(changehold.ErrInvalidRelease, &textbody.TooLargeError{Limit: 123}), 413, large, "123"},
		{"permission", identity.ErrDenied, 403, code(errcode.AccessDenied), "forbidden"},
		{"opening pending", changehold.ErrOpeningPending, 409, code(errcode.ChangeHoldChanged), "again"},
		{"changed", changehold.ErrChanged, 409, code(errcode.ChangeHoldChanged), "again"},
		{"none", changehold.ErrNone, 409, code(errcode.ChangeHoldNone), "no change hold"},
		{"running", changehold.ErrJobRuns, 409, code(errcode.ChangeHoldJobRuns), "cancel"},
		{"update", stack.ErrUpdateConflict, 409, code(errcode.UpdateConflict), "running update"},
		{"stale state", workspace.ErrConcurrentModification, 409, code(errcode.WorkspaceChangedConcurrently), "again"},
		{"encrypted", workspace.ErrClientEncrypted, 409, code(errcode.WorkspaceClientEncrypted), "forced-write"},
		{"claim", claim, 409, inUse, "Wait"},
		{"other job", &changehold.LockInUseError{Principal: holder, Job: "private-job"}, 409, inUse, "force-unlock"},
		{"state lock", locked, 409, inUse, "force-unlock with a reason"},
		{"denied with claim", errors.Join(identity.ErrDenied, claim), 403, code(errcode.AccessDenied), "forbidden"},
		{"corrupt holder", bad, 500, code(errcode.ServerInternal), "internal"},
		{"corrupt hold", changehold.ErrInvalid, 500, code(errcode.ServerInternal), "internal"},
		{"driver", errDriver, 500, code(errcode.ServerInternal), "internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := holdFailure(t, tc.err, tc.status)
			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, tc.status, []byte(body), tc.want)
			if !strings.Contains(body, tc.text) {
				t.Fatalf("missing %q in %s", tc.text, body)
			}
		})
	}
}

func TestHoldReleaseWithoutHolderDetails(t *testing.T) {
	t.Parallel()
	body := holdFailure(t, changehold.ErrInUse, 409)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, 409, []byte(body), errcodetest.Want{
		Code:        errcode.ChangeHoldInUse,
		Args:        map[string]any{"holder": "another-principal"},
		RequestBody: nil,
	})
	if strings.Contains(body, "force-unlock") {
		t.Fatal("recommended unlocking without evidence of a lock")
	}
}
