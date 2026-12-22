package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
)

// reuseHost answers the calls of an app connection. A test changes the fields
// between two calls.
type reuseHost struct {
	mu     sync.Mutex
	owner  string
	status int
	// path limits status to the paths that end with it.
	path  string
	now   time.Time
	reads int
	mints int
}

func (h *reuseHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()

	mint := strings.HasSuffix(r.URL.Path, "/access_tokens")
	app := strings.HasPrefix(r.URL.Path, "/app/installations/")

	switch {
	case mint:
		h.mints++
	case app:
		h.reads++
	default:
		// A call with an installation token.
	}

	switch {
	case h.status != 0 && strings.HasSuffix(r.URL.Path, h.path):
		w.WriteHeader(h.status)
	case mint:
		h.token(w, r)
	case app:
		// The installation cannot read the contents.
		writeAnswer(w, `{"account":{"id":7,"login":"`+h.owner+`"},"permissions":{"metadata":"read"}}`)
	default:
		writeAnswer(w, `{"sha":"`+strings.Repeat("a", 40)+`","commit":{"committer":{"date":"2023-01-01T00:00:00Z"}}}`)
	}
}

func (h *reuseHost) token(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}

	var ask readTokenRequest
	if json.Unmarshal(body, &ask) != nil || len(ask.Repositories) != 1 {
		// The token request of a Check names no repository.
		writeAnswer(w, `{"token":"probe"}`)

		return
	}

	answer, err := json.Marshal(map[string]any{
		"token": "token-" + strings.Repeat("i", h.mints), "permissions": ask.Permissions,
		"repository_selection": "selected", "repositories": []map[string]string{{"name": ask.Repositories[0]}},
		"expires_at": h.now.Add(time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		return
	}

	writeAnswer(w, string(answer))
}

func (h *reuseHost) set(edit func(h *reuseHost)) {
	h.mu.Lock()
	defer h.mu.Unlock()

	edit(h)
}

// wantSigned checks the number of the calls that the key of the app signed.
func (h *reuseHost) wantSigned(t *testing.T, reads, mints int) {
	t.Helper()

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.reads != reads || h.mints != mints {
		t.Fatalf("the app signed %d reads and %d token requests, want %d and %d", h.reads, h.mints, reads, mints)
	}
}

func (h *reuseHost) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.now
}

func newReuseHost(t *testing.T) (*reuseHost, *gitHub) {
	t.Helper()

	h := &reuseHost{
		mu: sync.Mutex{}, owner: "acme", status: 0, path: "", now: time.UnixMilli(1_700_000_000_000).UTC(),
		reads: 0, mints: 0,
	}
	r := newBudgetRigWith(t, 80, h.serve)
	r.opener.now = h.clock

	return h, r.open(t, "12345", "101")
}

// TestAGitTokenIsAnsweredAgainForFiveMinutes asks for the token of one
// repository at several ages of the last one.
func TestAGitTokenIsAnsweredAgainForFiveMinutes(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		age  time.Duration
		repo string
		same bool
	}{
		"at once":            {0, "acme/infra", true},
		"under five minutes": {5*time.Minute - time.Second, "acme/infra", true},
		"five minutes":       {5 * time.Minute, "acme/infra", false},
		"a clock set back":   {-time.Second, "acme/infra", false},
		"another repository": {0, "acme/other", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, f := newReuseHost(t)

			first, err := f.RepoToken(t.Context(), "acme/infra")
			if err != nil {
				t.Fatal(err)
			}

			value := string(first.Value)
			// A caller clears its token after use. It must not clear the kept one.
			clear(first.Value)
			h.set(func(h *reuseHost) { h.now = h.now.Add(tt.age) })

			second, err := f.RepoToken(t.Context(), tt.repo)
			if err != nil {
				t.Fatal(err)
			}

			if got := string(second.Value) == value; got != tt.same {
				t.Fatalf("the same token = %v, want %v", got, tt.same)
			}

			if left := second.ExpiresAt.Sub(h.clock()); left <= 55*time.Minute || left > time.Hour {
				t.Fatalf("the token lives %s more, want more than 55 minutes and at most one hour", left)
			}
		})
	}
}

// TestAGitTokenIsNotTheTokenOfTheReads checks that a token that leaves the
// server is not the one that the server reads with.
func TestAGitTokenIsNotTheTokenOfTheReads(t *testing.T) {
	t.Parallel()

	_, f := newReuseHost(t)

	read, err := f.readBearer(t.Context(), repoName{owner: "acme", name: "infra"})
	if err != nil {
		t.Fatal(err)
	}

	git, err := f.RepoToken(t.Context(), "acme/infra")
	if err != nil {
		t.Fatal(err)
	}

	if string(git.Value) == read {
		t.Fatal("RepoToken answered the token that the server reads with")
	}
}

// TestStale checks what ends the reuse of an adapter.
func TestStale(t *testing.T) {
	t.Parallel()

	head := func(ctx context.Context, f *gitHub) error {
		_, err := f.Head(ctx, "acme/infra", "main")

		return err
	}

	for name, tt := range map[string]struct {
		status int
		path   string
		use    func(ctx context.Context, f *gitHub) error
		want   bool
	}{
		"a read that passes":              {0, "", head, false},
		"a read with a 401":               {http.StatusUnauthorized, "/commits/main", head, true},
		"a read of a missing ref":         {http.StatusNotFound, "/commits/main", head, false},
		"a server error":                  {http.StatusInternalServerError, "/commits/main", head, false},
		"a token request with a 401":      {http.StatusUnauthorized, "/access_tokens", head, true},
		"a suspended installation":        {http.StatusForbidden, "/access_tokens", head, true},
		"a removed installation":          {http.StatusNotFound, "/access_tokens", head, true},
		"a repository that is not there":  {http.StatusUnprocessableEntity, "/access_tokens", head, false},
		"an installation read with a 401": {http.StatusUnauthorized, "/101", head, true},
		"a check": {0, "", func(ctx context.Context, f *gitHub) error {
			_, err := f.Check(ctx)

			return err
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, f := newReuseHost(t)
			h.set(func(h *reuseHost) { h.status, h.path = tt.status, tt.path })

			if err := tt.use(t.Context(), f); (err != nil) != (tt.status != 0) {
				t.Fatalf("the call = %v with the status %d", err, tt.status)
			}

			if got := f.Stale(); got != tt.want {
				t.Fatalf("Stale = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAReadDoesNotChangeTheCapabilities reads the installation, which has no
// permission for the contents. Another caller of the adapter still sees what a
// new adapter lists: only a Check changes that.
func TestAReadDoesNotChangeTheCapabilities(t *testing.T) {
	t.Parallel()

	_, f := newReuseHost(t)

	if _, err := f.installationOwner(t.Context()); err != nil {
		t.Fatal(err)
	}

	if !f.Capabilities().Has(forge.CapRepoToken) {
		t.Fatal("the read of one caller changed the capabilities of the next")
	}
}

// TestTheOwnerIsReadAgainAfterAMinute gives the account of the installation a
// new name. The adapter finds it one minute after its last read, and a caller
// that asks for other accounts signs no more than one call in a minute.
func TestTheOwnerIsReadAgainAfterAMinute(t *testing.T) {
	t.Parallel()

	h, f := newReuseHost(t)

	if _, err := f.RepoToken(t.Context(), "acme/infra"); err != nil {
		t.Fatal(err)
	}

	h.set(func(h *reuseHost) { h.owner = "renamed" })

	for range 5 {
		if _, err := f.RepoToken(t.Context(), "renamed/infra"); !errors.Is(err, forge.ErrNotFound) {
			t.Fatalf("RepoToken for another account = %v, want ErrNotFound", err)
		}
	}

	h.wantSigned(t, 1, 1)

	h.set(func(h *reuseHost) { h.now = h.now.Add(time.Minute) })

	if _, err := f.RepoToken(t.Context(), "renamed/infra"); err != nil {
		t.Fatalf("RepoToken after the new name = %v", err)
	}

	for range 5 {
		if _, err := f.RepoToken(t.Context(), "other/infra"); !errors.Is(err, forge.ErrNotFound) {
			t.Fatalf("RepoToken for another account = %v, want ErrNotFound", err)
		}
	}

	h.wantSigned(t, 2, 2)
}

// TestParallelCallersSignOneCall starts many callers of one adapter together.
func TestParallelCallersSignOneCall(t *testing.T) {
	t.Parallel()

	h, f := newReuseHost(t)
	start := make(chan struct{})

	var wg sync.WaitGroup

	for range 32 {
		wg.Go(func() {
			<-start

			if _, err := f.RepoToken(t.Context(), "acme/infra"); err != nil {
				t.Errorf("RepoToken: %v", err)
			}

			if _, err := f.Head(t.Context(), "acme/infra", "main"); err != nil {
				t.Errorf("Head: %v", err)
			}
		})
	}

	close(start)
	wg.Wait()

	h.wantSigned(t, 1, 2)
}

// TestAWaitingCallerCanLeave holds a turn. A caller with a canceled context
// leaves, and a caller that waited for a failed one runs its own call.
func TestAWaitingCallerCanLeave(t *testing.T) {
	t.Parallel()

	_, f := newReuseHost(t)

	done, err := f.turn(t.Context(), "acme/infra#git")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err = f.turn(ctx, "acme/infra#git"); !errors.Is(err, forge.ErrUnavailable) {
		t.Fatalf("the turn of a canceled caller = %v, want ErrUnavailable", err)
	}

	if _, err = f.RepoToken(ctx, "acme/infra"); !errors.Is(err, forge.ErrUnavailable) {
		t.Fatalf("RepoToken of a canceled caller = %v, want ErrUnavailable", err)
	}

	var got atomic.Pointer[forge.Token]

	var wg sync.WaitGroup

	wg.Go(func() {
		tok, callErr := f.RepoToken(t.Context(), "acme/infra")
		if callErr != nil {
			t.Errorf("RepoToken after the wait = %v", callErr)
		}

		got.Store(&tok)
	})

	// The holder of the turn kept no token, as after a failure.
	done()
	wg.Wait()

	if tok := got.Load(); tok == nil || len(tok.Value) == 0 {
		t.Fatal("the caller that waited got no token")
	}
}
