package identity_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

func TestNewJobAttempt(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		operation string
		token     int64
		want      string
	}{
		"an attempt":       {"op-1", 2, "op-1/2"},
		"no operation":     {"", 2, ""},
		"no token":         {"op-1", 0, ""},
		"a negative token": {"op-1", -1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := identity.NewJobAttempt(tc.operation, tc.token)
			if got.Reveal() != tc.want || got.Known() != (tc.want != "") || got != identity.StoredJobAttempt(tc.want) {
				t.Fatalf("NewJobAttempt = %q known %t, want %q", got.Reveal(), got.Known(), tc.want)
			}
		})
	}
}

// TestJobAttemptHidesItsName proves that no print and no JSON of the attempt, or of a
// value that holds it, shows the operation or the claim token.
func TestJobAttemptHidesItsName(t *testing.T) {
	t.Parallel()

	attempt := identity.NewJobAttempt("op-hidden", 73958126)

	for name, value := range map[string]any{
		"the attempt": attempt, "a pointer": &attempt, "a value that holds it": struct{ Attempt identity.JobAttempt }{attempt},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}

		text := string(data) + fmt.Sprintf(" %v %+v %#v", value, value, value)
		for _, secret := range []string{"op-hidden", "73958126"} {
			if strings.Contains(text, secret) {
				t.Errorf("the text of %s shows %q: %s", name, secret, text)
			}
		}
	}

	if attempt.String() != "[hidden]" || identity.StoredJobAttempt("").String() != "" {
		t.Errorf("String = %q and %q", attempt.String(), identity.StoredJobAttempt("").String())
	}
}
