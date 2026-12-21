package workspace

import (
	"errors"
	"strings"
	"testing"
)

// TestWriteChangeBoundsOverEncryptedCurrent sends hostile plain states
// directly to writeChangeOf with a current state in the encryption envelope
// of the client. The bounds of the written state apply, although the current
// state cannot be compared.
func TestWriteChangeBoundsOverEncryptedCurrent(t *testing.T) {
	t.Parallel()

	const cur = `{"meta":{},"encrypted_data":"x","encryption_version":"v0"}`

	deep := `{"resources":[{"type":"t","name":"a","instances":[{"index_key":0,"attributes":{"x":` +
		strings.Repeat("[", MaxStateDepth) + "0" + strings.Repeat("]", MaxStateDepth) + `}}]}]}`

	for _, tc := range []struct {
		name  string
		state string
		want  error
	}{
		{"deeper than the depth bound", deep, ErrStateBound},
		{"more instances than the limit", instancesDoc(MaxRollbackInstances + 1), ErrTooManyResources},
		{"resources that are not a list", `{"resources":1}`, ErrInvalidState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := writeChangeOf(t.Context(), []byte(tc.state), []byte(cur), "sv-cur")
			if !errors.Is(err, tc.want) || got.Encrypted || got.Current != "" {
				t.Fatalf("writeChangeOf = %+v, %v, want no facts and %v", got, err, tc.want)
			}
		})
	}

	got, err := writeChangeOf(t.Context(), []byte(instancesDoc(MaxRollbackInstances)), []byte(cur), "sv-cur")
	if err != nil || !got.Encrypted || got.Current != "sv-cur" || got.Resources != 0 || got.Removed != nil {
		t.Fatalf("writeChangeOf at the limit = %+v, %v, want only the encryption flag", got, err)
	}
}
