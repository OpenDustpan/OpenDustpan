package audit //nolint:testpackage // The route wrapper is unexported: a test gives it a row that the route table never holds.

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// The refusals of the adapter, so the external tests check their codes
// without a request.
var (
	ErrMissingOrganization = errMissingOrganization
	ErrRemovedPaging       = errRemovedPaging
	ErrPageSize            = errPageSize
	ErrUnreadableQuery     = errUnreadableQuery
	ErrPageToken           = errPageToken
	ErrInvalidSequence     = errInvalidSequence
	ErrNoEntryReader       = errNoEntryReader
	ErrNoObjectLister      = errNoObjectLister
	ErrInvalidFormat       = errInvalidFormat
	ErrInvalidTime         = errInvalidTime
	ErrInvalidRange        = errInvalidRange
	ErrInvalidFromSequence = errInvalidFromSequence
	ErrExportNotRecorded   = errExportNotRecorded
)

// ServeRoute returns the enforcement wrapper of route.
func (h *Handler) ServeRoute(rt Route) http.HandlerFunc { return h.enforce(rt) }

// PageCursorBefore returns the sequence of token for scope, so the external
// tests send a token directly to the decoder.
func PageCursorBefore(token string, scope namespace.Name) (int64, error) {
	cursor, err := decodePageCursor(token, scope)

	return cursor.before, err
}

// ValidatePageTokenMemberNames returns the answer of the page-token
// member-name check, so the external tests send a token body to the check
// directly.
func ValidatePageTokenMemberNames(token string) error {
	return checkPageTokenMemberNames(token)
}

// WriteError writes the answer of err as a handler of the API does, so the
// external tests check the code of an error that no request of the test
// reaches.
func WriteError(ctx context.Context, w http.ResponseWriter, err error) {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)
	h.writeError(ctx, w, err)
}

// SetExportLimit sets the time limit of one export, so a test does not wait
// for the real limit. Call it before the handler serves a request.
func (h *Handler) SetExportLimit(limit time.Duration) { h.exportLimit = limit }
