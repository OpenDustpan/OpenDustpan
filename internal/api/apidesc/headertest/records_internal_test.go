package headertest

import (
	"net/http"
	"strings"
	"testing"
)

// TestRecordProblem proves that the check fails for a record that keeps a
// secret, for a record that lost its answer, and for an unknown operation, and
// that no message holds the first answer.
func TestRecordProblem(t *testing.T) {
	t.Parallel()

	first := Answer{Status: http.StatusCreated, Header: nil, Body: `{"secret":"s3cret-value"}`}
	refused := Answer{
		Status: http.StatusConflict, Header: nil, Body: `{"errorCode":"request.idempotency-key-replayed-secret"}`,
	}
	otherConflict := Answer{Status: http.StatusConflict, Header: nil, Body: `{"errorCode":"request.conflict"}`}

	for name, tc := range map[string]struct {
		id    string
		again Answer
		want  string
	}{
		"object ID kept":            {id: "createOwnToken", again: refused, want: ""},
		"secret repeated":           {id: "createOwnToken", again: first, want: "must keep only the object ID"},
		"another conflict":          {id: "createOwnToken", again: otherConflict, want: "must keep only the object ID"},
		"answer kept":               {id: "createProfile", again: first, want: ""},
		"answer lost":               {id: "createProfile", again: refused, want: "want the first answer"},
		"answer of another status":  {id: "createProfile", again: otherConflict, want: "want the first answer"},
		"operation not in the list": {id: "makeThing", again: first, want: "does not say what the replay record keeps"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := recordProblem(tc.id, first, tc.again)
			if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("problem = %q, want %q", got, tc.want)
			}

			if strings.Contains(got, "s3cret-value") {
				t.Error("the problem holds the secret")
			}
		})
	}
}
