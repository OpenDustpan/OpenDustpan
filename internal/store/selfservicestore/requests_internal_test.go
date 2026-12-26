package selfservicestore

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestCheckScopeOfQuotesTheNames proves that the message quotes a hostile name
// alone, with no help from the check of the names.
func TestCheckScopeOfQuotesTheNames(t *testing.T) {
	t.Parallel()

	err := checkScopeOf(
		selfservice.RequestRef{Namespace: "billing", Blueprint: "postgres", Name: "a\r\nlevel=INFO forged"},
		namespace.Fence{Namespace: "payments", FailoverVersion: 1},
	)
	if err == nil {
		t.Fatal("checkScopeOf(a hostile name) = nil, want ErrFenced")
	}

	if !errors.Is(err, namespace.ErrFenced) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Errorf("checkScopeOf(a hostile name) = %q, want ErrFenced with no line break", err)
	}
}
