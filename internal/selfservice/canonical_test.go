package selfservice_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/jcs"
	"opendustpan.org/opendustpan/internal/selfservice"
)

func TestCanonicalJSONErrors(t *testing.T) {
	t.Parallel()

	_, err := selfservice.CanonicalJSON([]byte(`{`))
	if !errors.Is(err, selfservice.ErrInvalid) || !errors.Is(err, jcs.ErrInvalid) {
		t.Errorf("CanonicalJSON = %v, want ErrInvalid of both packages", err)
	}
}
