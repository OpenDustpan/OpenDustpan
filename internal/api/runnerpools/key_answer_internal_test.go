package runnerpools

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestStoredAnswersAlone checks the functions that make the stored answers
// without the middleware: the answer of a join token holds nothing of the
// token, and a result of another type makes no answer.
func TestStoredAnswersAlone(t *testing.T) {
	t.Parallel()

	tok := runner.JoinToken{
		ID: "rjt-1", Pool: "rp-1", SHA256: "digest", CreatedBy: "alice", CreatedAt: time.Time{},
		ExpiresAt: time.Time{}, UsedAt: time.Time{}, UsedBy: "", RevokedAt: time.Time{},
	}

	got, err := joinTokenAnswer(tok)
	if err != nil || got.Status != http.StatusCreated || len(got.Body) != 0 || len(got.Headers) != 0 {
		t.Fatalf("joinTokenAnswer = %+v, %v, want 201 alone", got, err)
	}

	if id := joinTokenID(tok); id != "rjt-1" {
		t.Fatalf("joinTokenID = %q", id)
	}

	if id := joinTokenID("secret"); id != "" {
		t.Fatalf("joinTokenID of another type = %q, want none", id)
	}

	if _, err = joinTokenAnswer("secret"); !errors.Is(err, errStoreResult) {
		t.Fatalf("joinTokenAnswer of another type = %v, want %v", err, errStoreResult)
	}

	if _, err = poolAnswer(http.StatusCreated)(tok); !errors.Is(err, errStoreResult) {
		t.Fatalf("poolAnswer of a join token = %v, want %v", err, errStoreResult)
	}
}
