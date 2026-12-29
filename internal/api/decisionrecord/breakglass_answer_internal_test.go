package decisionrecord

import (
	"errors"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// TestIssuedAnswerTakesOnlyAPass proves that the key keeps no answer for a result that
// is no pass, and that the answer for a pass holds no body.
func TestIssuedAnswerTakesOnlyAPass(t *testing.T) {
	t.Parallel()

	for name, result := range map[string]any{
		"no result": nil, "a text": "bgp-1", "a pointer": new(gate.BreakGlassPass),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := issuedAnswer(result); !errors.Is(err, errPassResult) {
				t.Errorf("issuedAnswer = %v, want %v", err, errPassResult)
			}

			if id := recordOfPass(result); id != "" {
				t.Errorf("recordOfPass = %q, want no ID", id)
			}
		})
	}

	var pass gate.BreakGlassPass

	answer, err := issuedAnswer(pass)
	if err != nil || answer.Status != http.StatusCreated || len(answer.Body) != 0 || len(answer.Headers) != 0 {
		t.Errorf("issuedAnswer of a pass = %+v, %v, want the status 201 alone", answer, err)
	}
}
