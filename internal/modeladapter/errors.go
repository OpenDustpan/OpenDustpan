package modeladapter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
)

// statusOverloaded is the status of a server that is overloaded. It is not in
// net/http.
const statusOverloaded = 529

// StatusEvent stands for an error event in a stream that has the status 200.
const StatusEvent = 0

// errorFields is the part of an error body that the mapping reads.
type errorFields struct {
	Type string
	Code string
}

// errorDoc is the error object of an error body. It has no text member:
// the mapping never reads the text.
type errorDoc struct {
	Error errorObject `json:"error"`
}

type errorObject struct {
	Type string          `json:"type"`
	Code json.RawMessage `json:"code"`
}

// MapError maps the status and the error body of a failed call to a
// sentinel of the port. It reads error.type and error.code of the body and
// never its text. StatusEvent stands for an error event in a stream that has
// the status 200.
func MapError(status int, h http.Header, body []byte, s agent.ModelSettings, now time.Time) error {
	f := parseErrorFields(body)
	quota := f.in(s.QuotaCodes)
	tooLong := f.in(s.ContextCodes)

	if status == StatusEvent {
		return eventError(quota, tooLong)
	}

	if status == http.StatusTooManyRequests {
		if quota {
			return fmt.Errorf("%w: status %d", agent.ErrModelQuota, status)
		}

		return agent.RateLimitError{RetryAfter: ParseWait(h, s.WaitHeaders, now)}
	}

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: status %d", agent.ErrModelAuth, status)
	case status == http.StatusPaymentRequired:
		return fmt.Errorf("%w: status %d", agent.ErrModelQuota, status)
	case tooLong && (status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge):
		return fmt.Errorf("%w: status %d", agent.ErrContextTooLong, status)
	case unavailableStatus(status):
		return fmt.Errorf("%w: status %d", agent.ErrModelUnavailable, status)
	default:
		// Other 4xx, a redirect and any status that no row names stop the
		// run: fail closed.
		return fmt.Errorf("%w: status %d", agent.ErrModelRequest, status)
	}
}

func eventError(quota, tooLong bool) error {
	switch {
	case quota:
		return fmt.Errorf("%w: error event", agent.ErrModelQuota)
	case tooLong:
		return fmt.Errorf("%w: error event", agent.ErrContextTooLong)
	default:
		return fmt.Errorf("%w: error event in a stream", agent.ErrModelUnavailable)
	}
}

func unavailableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusConflict, statusOverloaded:
		return true
	default:
		return status >= http.StatusInternalServerError && status <= statusOverloaded
	}
}

func (f errorFields) in(list []string) bool {
	return (f.Type != "" && slices.Contains(list, f.Type)) || (f.Code != "" && slices.Contains(list, f.Code))
}

// parseErrorFields returns error.type and error.code of an error body. A
// code can be a string or a number. Anything else is empty.
func parseErrorFields(body []byte) errorFields {
	var doc errorDoc
	if json.Unmarshal(body, &doc) != nil {
		return errorFields{Type: "", Code: ""}
	}

	f := errorFields{Type: doc.Error.Type, Code: ""}

	var s string
	if json.Unmarshal(doc.Error.Code, &s) == nil {
		f.Code = s

		return f
	}

	var n json.Number
	if json.Unmarshal(doc.Error.Code, &n) == nil {
		f.Code = n.String()
	}

	return f
}
