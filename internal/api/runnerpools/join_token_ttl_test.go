package runnerpools_test

import (
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
)

// TestJoinTokenTTLRoute proves the lifetime of a join token at the route: a
// create with ttl 0 expires one hour after the create, and a create with a
// ttl of 8 days answers 400 with runner.invalid and stores no token.
func TestJoinTokenTTLRoute(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	pool := e.createPool()
	path := "/api/dustpan/v1/namespaces/acme/runner-pools/" + pool + "/join-tokens"

	status, body := e.admin(http.MethodPost, path, map[string]any{"ttl": 0})
	if status != http.StatusCreated {
		t.Fatalf("create with ttl 0 = %d %s, want 201", status, body)
	}

	var created struct {
		CreatedAt time.Time `json:"createdAt"`
		ExpiresAt time.Time `json:"expiresAt"`
	}

	decode(t, body, &created)

	if got := created.ExpiresAt.Sub(created.CreatedAt); got != time.Hour {
		t.Errorf("expiresAt - createdAt = %s, want 1h", got)
	}

	eightDays := (8 * 24 * time.Hour).Milliseconds()

	status, body = e.admin(http.MethodPost, path, map[string]any{"ttl": eightDays})

	var refused struct {
		ErrorCode string `json:"errorCode"`
	}

	decode(t, body, &refused)

	if status != http.StatusBadRequest || refused.ErrorCode != errcode.RunnerInvalid {
		t.Fatalf("create with ttl 8 days = %d %s, want 400 with %s", status, body, errcode.RunnerInvalid)
	}

	status, body = e.admin(http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("list join tokens = %d %s, want 200", status, body)
	}

	var listing tokenListing

	decode(t, body, &listing)

	if len(listing.JoinTokens) != 1 {
		t.Errorf("join tokens = %d, want 1: the refused create stores no token", len(listing.JoinTokens))
	}
}
