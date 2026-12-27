package tfe

import (
	"log/slog"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/pkg/identity"
)

// WriteErrorForTest answers err as writeError does, through a handler that
// holds only a logger that discards, to a person. Only tests reach it.
func WriteErrorForTest(w http.ResponseWriter, r *http.Request, err error) {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)
	h.writeError(holdername.WithCaller(r.Context(), testPerson()), w, err)
}

// testPerson returns a caller with no mark of a job token.
func testPerson() identity.Principal {
	var p identity.Principal

	p.Subject = "user-1"

	return p
}

// The sentinels of the adapter, for the tests of their codes.
var (
	ErrInvalidBodyForTest       = errInvalidBody
	ErrInvalidQueryForTest      = errInvalidQuery
	ErrMissingFilterForTest     = errMissingFilter
	ErrRevealPathTooLongForTest = errRevealPathTooLong
)
