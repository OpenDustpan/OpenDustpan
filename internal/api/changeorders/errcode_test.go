package changeorders_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errUnknown is an error that no case of the adapter knows.
var errUnknown = errors.New("driver: connection reset")

// TestEveryErrorAnswerHasACode fails for an error of the change order API
// that answers without a code of the catalog or with the wrong status.
func TestEveryErrorAnswerHasACode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"unauthenticated", identity.ErrUnauthenticated, http.StatusUnauthorized, errcode.AuthUnauthenticated},
		{"denied", identity.ErrDenied, http.StatusForbidden, errcode.AccessDenied},
		{"unknown namespace", namespace.ErrNotFound, http.StatusNotFound, errcode.NamespaceNotFound},
		{"fenced", namespace.ErrFenced, http.StatusConflict, errcode.NamespaceFenced},
		{"invalid", changeorder.ErrInvalid, http.StatusBadRequest, errcode.ChangeOrderInvalid},
		{"reason required", changeorder.ErrReasonRequired, http.StatusBadRequest, errcode.ChangeOrderReasonRequired},
		{"not found", changeorder.ErrNotFound, http.StatusNotFound, errcode.ChangeOrderNotFound},
		{"conflict", changeorder.ErrConflict, http.StatusConflict, errcode.ChangeOrderConflict},
		{"transition", changeorder.ErrTransition, http.StatusConflict, errcode.ChangeOrderTransition},
		{"finished", changeorder.ErrFinished, http.StatusConflict, errcode.ChangeOrderFinished},
		{"applying", changeorder.ErrApplying, http.StatusConflict, errcode.ChangeOrderApplying},
		{"not author", changeorder.ErrNotAuthor, http.StatusForbidden, errcode.ChangeOrderNotAuthor},
		{"agent", changeorder.ErrAgentDenied, http.StatusForbidden, errcode.ChangeOrderAgentDenied},
		{"limit", changeorder.ErrLimit, http.StatusUnprocessableEntity, errcode.ChangeOrderLimit},
		{"unknown error", errUnknown, http.StatusInternalServerError, errcode.ServerInternal},
	}

	for _, tc := range tests {
		for _, err := range []error{tc.err, fmt.Errorf("close the change order: %w", tc.err)} {
			t.Run(tc.name+"/"+err.Error(), func(t *testing.T) {
				t.Parallel()

				rec := httptest.NewRecorder()
				changeorders.WriteError(t.Context(), rec, err)

				errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, tc.status, rec.Body.Bytes(),
					errcodetest.Want{Code: tc.code, Args: nil, RequestBody: nil})
			})
		}
	}
}
