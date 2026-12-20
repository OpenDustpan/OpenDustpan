package jobs_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// checkNoRedaction checks that a refused request changed no state: the service
// got no call, and the refusal wrote one denial entry of unit:redact on the unit
// with a fixed reason and no text of the request.
func checkNoRedaction(t *testing.T, r *actionsRig) {
	t.Helper()

	if n := len(r.svc.redacted()); n != 0 {
		t.Errorf("service calls = %d, want none", n)
	}

	if n := len(r.entries.entries); n != 1 {
		t.Fatalf("audit entries = %d, want 1", n)
	}

	e := r.entries.entries[0]
	if e.Action != string(identity.ActionUnitRedact) || e.Outcome != audit.OutcomeDenied ||
		e.Object != "opentofu:acme/net" {
		t.Errorf("entry = %+v, want a denial of unit:redact on the unit", e)
	}

	if !strings.Contains(e.Reason, "request is not valid") {
		t.Errorf("reason = %q, want the fixed reason of a refused request", e.Reason)
	}

	// The entry never holds the text of a match.
	if text := fmt.Sprintf("%+v", e); strings.Contains(text, "hunter2") || strings.Contains(text, "aaaa") {
		t.Errorf("entry holds the text of a match: %s", text)
	}
}

// TestHostileRedactEmptyMatchIsRefused sends an empty match to the handler
// alone. The handler answers 400 and changes no state.
func TestHostileRedactEmptyMatchIsRefused(t *testing.T) {
	t.Parallel()

	const bad = http.StatusBadRequest

	tests := []bodyCase{
		refusedBody("one empty match", `{"version":"jlv-1","substitutions":[{"match":""}],"reason":"r"}`, bad,
			errcode.JobInvalid),
		refusedBody("empty match after a valid one",
			`{"version":"jlv-1","substitutions":[{"match":"a"},{"match":""}],"reason":"r"}`, bad, errcode.JobInvalid),
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newActionsRig(t, holdsRedact()...)

			checkRefusedBody(t, r, redactURL(), tc, jobsapi.MaxRedactBody)
			checkNoRedaction(t, r)
		})
	}
}

// TestHostileRedactMatchOverTheSizeLimitIsRefused sends a match that is longer
// than job.MaxSubstitutionBytes to the handler alone. The handler answers 400
// and changes no state.
func TestHostileRedactMatchOverTheSizeLimitIsRefused(t *testing.T) {
	t.Parallel()

	const bad = http.StatusBadRequest

	over := strings.Repeat("a", job.MaxSubstitutionBytes+1)

	tests := []bodyCase{
		refusedBody("one match over the limit",
			`{"version":"jlv-1","substitutions":[{"match":"`+over+`"}],"reason":"r"}`, bad, errcode.JobInvalid),
		refusedBody("match over the limit after a valid one",
			`{"version":"jlv-1","substitutions":[{"match":"a"},{"match":"`+over+`"}],"reason":"r"}`, bad,
			errcode.JobInvalid),
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newActionsRig(t, holdsRedact()...)

			checkRefusedBody(t, r, redactURL(), tc, jobsapi.MaxRedactBody)
			checkNoRedaction(t, r)
		})
	}
}

// TestHostileRedactVersionOverTheSizeLimitIsRefused sends a version of
// lowercase letters and digits that is longer than 64 bytes to the handler
// alone. The handler answers 400 and changes no state.
func TestHostileRedactVersionOverTheSizeLimitIsRefused(t *testing.T) {
	t.Parallel()

	const maxVersionBytes = 64

	over := job.LogVersionIDPrefix + strings.Repeat("a1", maxVersionBytes)[:maxVersionBytes-len(job.LogVersionIDPrefix)+1]

	if len(over) != maxVersionBytes+1 {
		t.Fatalf("test version has %d bytes, want %d", len(over), maxVersionBytes+1)
	}

	r := newActionsRig(t, holdsRedact()...)

	body := `{"version":"` + over + `","substitutions":[{"match":"hunter2"}],"reason":"r"}`
	tc := refusedBody("version over the limit", body, http.StatusBadRequest, errcode.JobInvalid)

	checkRefusedBody(t, r, redactURL(), tc, jobsapi.MaxRedactBody)
	checkNoRedaction(t, r)
}

// TestHostileRedactVersionThatIsNotAnIDIsRefused sends a version that is no ID
// of a log version to the handler alone. The handler answers 400 and changes no
// state. The version becomes part of a blob key, so a path part must be refused.
func TestHostileRedactVersionThatIsNotAnIDIsRefused(t *testing.T) {
	t.Parallel()

	const bad = http.StatusBadRequest

	versions := []string{
		"",             // no ID at all
		"abc123",       // an ID without the prefix of a log version
		"../jlv-1",     // a path part that leaves the key of the job
		"jlv-1/2",      // a separator in the ID
		"pln-1",        // the prefix of another kind of ID
		"jlv-",         // no characters after the prefix
		"jlv-ABC",      // upper-case characters are outside the allowlist
		"jlv-1 2",      // a space is outside the allowlist
		"jlv-1\\n",     // a control character, escaped in the JSON text
		"jlv-1\\u0000", // a NUL, escaped in the JSON text
	}

	for _, v := range versions {
		t.Run(v, func(t *testing.T) {
			t.Parallel()

			r := newActionsRig(t, holdsRedact()...)

			body := `{"version":"` + v + `","substitutions":[{"match":"hunter2"}],"reason":"r"}`
			tc := refusedBody("version "+v, body, bad, errcode.JobInvalid)

			checkRefusedBody(t, r, redactURL(), tc, jobsapi.MaxRedactBody)
			checkNoRedaction(t, r)
		})
	}
}

// largestRedactBody returns the body of a redaction at the bounds of each
// field, with each byte in its longest JSON form: job.MaxSubstitutions matches
// of job.MaxSubstitutionBytes control bytes, each one a \u00XX escape, and a
// reason of history.MaxReasonLength runes outside the Basic Multilingual
// Plane, each one a surrogate pair of escapes.
func largestRedactBody() string {
	match := strings.Repeat(`\u0001`, job.MaxSubstitutionBytes)
	subs := make([]string, job.MaxSubstitutions)

	for i := range subs {
		subs[i] = `{"match":"` + match + `"}`
	}

	reason := strings.Repeat(`\ud83d\ude00`, history.MaxReasonLength)

	return `{"version":"jlv-1","substitutions":[` + strings.Join(subs, ",") + `],"reason":"` + reason + `"}`
}

// TestRedactLargestValidRequestIsAccepted sends the largest request that the
// bounds of a redaction allow. The body limit is derived from the bounds, so
// the handler passes the request to the service.
func TestRedactLargestValidRequestIsAccepted(t *testing.T) {
	t.Parallel()

	body := largestRedactBody()
	if len(body) > jobsapi.MaxRedactBody {
		t.Fatalf("largest valid body has %d bytes, over the limit %d", len(body), jobsapi.MaxRedactBody)
	}

	r := newActionsRig(t, holdsRedact()...)

	rec := r.post(t, redactURL(), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %.200s, want 200", rec.Code, rec.Body.String())
	}

	calls := r.svc.redacted()
	if len(calls) != 1 || len(calls[0].req.Substitutions) != job.MaxSubstitutions {
		t.Fatalf("service calls = %d, want 1 with %d substitutions", len(calls), job.MaxSubstitutions)
	}

	for i, s := range calls[0].req.Substitutions {
		if len(s.Match) != job.MaxSubstitutionBytes {
			t.Fatalf("match %d has %d bytes, want %d", i, len(s.Match), job.MaxSubstitutionBytes)
		}
	}
}

// TestHostileRedactBodyOverTheLimitIsRefused sends a body that is one byte
// longer than the derived limit to the handler alone. The handler answers 413
// with the limit and changes no state.
func TestHostileRedactBodyOverTheLimitIsRefused(t *testing.T) {
	t.Parallel()

	head := `{"version":"jlv-1","substitutions":[{"match":"hunter2"}],"reason":"`
	tail := `"}`
	body := head + strings.Repeat("r", jobsapi.MaxRedactBody+1-len(head)-len(tail)) + tail

	if len(body) != jobsapi.MaxRedactBody+1 {
		t.Fatalf("test body has %d bytes, want %d", len(body), jobsapi.MaxRedactBody+1)
	}

	r := newActionsRig(t, holdsRedact()...)

	tc := refusedBody("one byte over the limit", body, http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge)

	checkRefusedBody(t, r, redactURL(), tc, jobsapi.MaxRedactBody)
	checkNoRedaction(t, r)
}

// TestHostileRedactMatchThatIsNotUTF8IsRefused sends a match with a byte that
// is not valid UTF-8, and a match with a lone surrogate escape, to the handler
// alone. A JSON string holds only UTF-8 text, so the handler answers 400 and
// changes no state.
func TestHostileRedactMatchThatIsNotUTF8IsRefused(t *testing.T) {
	t.Parallel()

	const bad = http.StatusBadRequest

	tests := []bodyCase{
		refusedBody("byte that is not UTF-8",
			"{\"version\":\"jlv-1\",\"substitutions\":[{\"match\":\"a\xffb\"}],\"reason\":\"r\"}", bad,
			errcode.RequestBodyInvalid),
		refusedBody("lone surrogate escape",
			`{"version":"jlv-1","substitutions":[{"match":"a\ud800b"}],"reason":"r"}`, bad,
			errcode.RequestBodyInvalid),
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newActionsRig(t, holdsRedact()...)

			checkRefusedBody(t, r, redactURL(), tc, jobsapi.MaxRedactBody)
			checkNoRedaction(t, r)
		})
	}
}
