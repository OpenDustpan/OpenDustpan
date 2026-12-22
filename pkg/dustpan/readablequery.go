package dustpan

import (
	"encoding/json"
	"net/http"
	"net/url"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// unreadableQueryMessage is the message of the refusal of withReadableQuery.
// It does not repeat the query, which can hold a secret.
const unreadableQueryMessage = "the query cannot be read: send each value percent-encoded, with & between the pairs"

// withReadableQuery refuses a request to an API with 400 when a part of its
// query does not parse, for example a raw semicolon or a bad percent escape.
// net/url leaves such a part out of the values, so a handler that does not
// check the parse error answers as if the client did not send the part: a list
// comes back without its filter.
//
// The refusal comes before authentication, in the error shape of the adapter
// of the path. It holds no data of the installation.
//
// Defense in depth: some handlers check the parse error too. This check does
// not rely on them, and they do not rely on it.
func withReadableQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shape, api := adapterShape(r.URL.Path)
		if !api {
			next.ServeHTTP(w, r)

			return
		}

		if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
			writeUnreadableQuery(w, shape)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// writeUnreadableQuery answers 400 in the error shape of one adapter.
func writeUnreadableQuery(w http.ResponseWriter, shape errorShape) {
	w.Header().Set("Cache-Control", "no-store")

	switch shape {
	case shapeTFE:
		writeBadRequest(w, "application/vnd.api+json", maintenanceTFEDocument{Errors: []maintenanceTFEError{{
			Status: "400",
			Code:   errcode.RequestInvalidQuery,
			Title:  "bad request",
			Detail: unreadableQueryMessage,
		}}})
	case shapeHTTPBackend:
		http.Error(w, unreadableQueryMessage, http.StatusBadRequest)
	case shapeRunner:
		writeBadRequest(w, "application/json", maintenanceRunnerError{
			Code: protocol.ErrorInvalid, Message: unreadableQueryMessage,
		})
	case shapeWebhook:
		// A Git host shows the status of a delivery and reads no body.
		w.WriteHeader(http.StatusBadRequest)
	case shapePulumi, shapeInventory:
		writeRouteError(w, http.StatusBadRequest, unreadableQueryMessage, routeAnswer(errcode.RequestInvalidQuery))
	default:
		// Defense in depth: adapterShape gives only the shapes above. This
		// case does not rely on it, and refuses an unknown shape with no body.
		w.WriteHeader(http.StatusBadRequest)
	}
}

// writeBadRequest answers 400 with doc as JSON of the media type mediaType.
func writeBadRequest(w http.ResponseWriter, mediaType string, doc any) {
	w.Header().Set("Content-Type", mediaType)
	w.WriteHeader(http.StatusBadRequest)

	if err := json.NewEncoder(w).Encode(doc); err != nil {
		// The client has gone; there is nothing to report.
		return
	}
}
