package jobs_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
)

// checkNoRedaction checks that a refused request changed no state: the service
// got no call and no audit entry was written.
func checkNoRedaction(t *testing.T, r *actionsRig) {
	t.Helper()

	if n := len(r.svc.redacted()); n != 0 {
		t.Errorf("service calls = %d, want none", n)
	}

	if n := len(r.entries.entries); n != 0 {
		t.Errorf("audit entries = %d, want none", n)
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

			checkRefusedBody(t, r, redactURL(), tc, 1<<20)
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

			checkRefusedBody(t, r, redactURL(), tc, 1<<20)
			checkNoRedaction(t, r)
		})
	}
}

// TestHostileRedactVersionThatIsNotAnIDIsRefused sends a version that is no ID
// of a log version to the handler alone. The handler answers 400 and changes no
// state. The version becomes part of a blob key, so a path part must be refused.
func TestHostileRedactVersionThatIsNotAnIDIsRefused(t *testing.T) {
	t.Parallel()

	const bad = http.StatusBadRequest

	versions := []string{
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

			checkRefusedBody(t, r, redactURL(), tc, 1<<20)
			checkNoRedaction(t, r)
		})
	}
}
