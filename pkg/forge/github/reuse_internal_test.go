package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	path string
	// limited adds the header of a rate limit to the answers with status.
	limited bool
	now     time.Time
	reads   int
	mints   int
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
		if h.limited {
			w.Header().Set("Retry-After", "60")
		}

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
		mu: sync.Mutex{}, owner: "acme", status: 0, path: "", limited: false,
		now: time.UnixMilli(1_700_000_000_000).UTC(), reads: 0, mints: 0,
	}
	r := newBudgetRigWith(t, 80, h.serve)
	r.opener.now = h.clock

	return h, r.open(t, "12345", "101")
}

// TestAStepNeverGetsTheTokenOfTheFetch asks for tokens in every order. GitHub
// lets each holder of a token revoke it, so the token of a step is never the
// token of another step or of the server, before and after it.
func TestAStepNeverGetsTheTokenOfTheFetch(t *testing.T) {
	t.Parallel()

	_, f := newReuseHost(t)
	steps, server := make([]string, 0, 6), make([]string, 0, 3)

	take := func(tok forge.Token, err error) string {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}

		return string(tok.Value)
	}

	for range 3 {
		steps = append(steps, take(f.RepoToken(t.Context(), "acme/infra")))
		server = append(server, take(f.SharedRepoToken(t.Context(), "acme/infra")))
		steps = append(steps, take(f.RepoToken(t.Context(), "acme/infra")))

		// Until the Git host refuses it, the server uses one token.
		again, err := f.SharedRepoToken(t.Context(), "acme/infra")
		if last := server[len(server)-1]; take(again, err) != last || again.Scoped {
			t.Fatal("the server got another token, or one that a runner may get")
		}

		f.DropSharedToken("acme/infra", again)
	}

	all := slices.Concat(steps, server)
	slices.Sort(all)

	if n := len(slices.Compact(all)); n != 9 {
		t.Fatalf("6 steps and 3 refused tokens of the server gave %d tokens, want 9", n)
	}
}

// TestDropSharedToken tells the adapter that the Git host refused a token.
func TestDropSharedToken(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		repo  string
		value string
		same  bool
	}{
		"the token":                {"acme/infra", "", false},
		"an older token":           {"acme/infra", "older", true},
		"another repository":       {"acme/other", "", true},
		"a name that is not valid": {"acme", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, f := newReuseHost(t)

			first, err := f.SharedRepoToken(t.Context(), "acme/infra")
			if err != nil {
				t.Fatal(err)
			}

			refused := first
			if tt.value != "" {
				refused.Value = []byte(tt.value)
			}

			f.DropSharedToken(tt.repo, refused)

			second, err := f.SharedRepoToken(t.Context(), "acme/infra")
			if err != nil {
				t.Fatal(err)
			}

			if got := bytes.Equal(second.Value, first.Value); got != tt.same {
				t.Fatalf("the same token = %v, want %v", got, tt.same)
			}
		})
	}
}

// TestAnOldTokenIsNotUsedForANewCall reads near the end of the token, which
// lives one hour. A call can make several requests, so it needs four minutes.
func TestAnOldTokenIsNotUsedForANewCall(t *testing.T) {
	t.Parallel()

	for age, mints := range map[time.Duration]int{
		56*time.Minute - time.Second: 1,
		56 * time.Minute:             2,
	} {
		t.Run(age.String(), func(t *testing.T) {
			t.Parallel()

			h, f := newReuseHost(t)

			for _, wait := range []time.Duration{0, age} {
				h.set(func(h *reuseHost) { h.now = h.now.Add(wait) })

				if _, err := f.Head(t.Context(), "acme/infra", "main"); err != nil {
					t.Fatal(err)
				}
			}

			h.wantSigned(t, 1, mints)
		})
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
		status  int
		path    string
		limited bool
		use     func(ctx context.Context, f *gitHub) error
		want    bool
	}{
		"a read that passes":                 {0, "", false, head, false},
		"a read with a 401":                  {http.StatusUnauthorized, "/commits/main", false, head, true},
		"a read of a missing ref":            {http.StatusNotFound, "/commits/main", false, head, false},
		"a server error":                     {http.StatusInternalServerError, "/commits/main", false, head, false},
		"a token request with a 401":         {http.StatusUnauthorized, "/access_tokens", false, head, true},
		"a suspended installation":           {http.StatusForbidden, "/access_tokens", false, head, true},
		"a removed installation":             {http.StatusNotFound, "/access_tokens", false, head, true},
		"a repository that is not there":     {http.StatusUnprocessableEntity, "/access_tokens", false, head, false},
		"an installation read with a 401":    {http.StatusUnauthorized, "/101", false, head, true},
		"a rate limit of the token requests": {http.StatusForbidden, "/access_tokens", true, head, false},
		"a check": {0, "", false, func(ctx context.Context, f *gitHub) error {
			_, err := f.Check(ctx)

			return err
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, f := newReuseHost(t)
			h.set(func(h *reuseHost) { h.status, h.path, h.limited = tt.status, tt.path, tt.limited })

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

			if _, err := f.SharedRepoToken(t.Context(), "acme/infra"); err != nil {
				t.Errorf("SharedRepoToken: %v", err)
			}

			if _, err := f.Head(t.Context(), "acme/infra", "main"); err != nil {
				t.Errorf("Head: %v", err)
			}
		})
	}

	close(start)
	wg.Wait()

	h.wantSigned(t, 1, 1)
}

// errAsk is the failure of a call that GitHub answered.
var errAsk = errors.New("ask failed")

// turnRig runs callers of shared for one key in a synctest bubble.
type turnRig struct {
	f     *gitHub
	calls atomic.Int64
	kept  atomic.Pointer[string]
	wg    sync.WaitGroup
}

func (r *turnRig) find() (string, bool) {
	if v := r.kept.Load(); v != nil {
		return *v, true
	}

	return "", false
}

// lead starts the first caller. Its call gives answer after end closes.
func (r *turnRig) lead(ctx context.Context, end <-chan struct{}, answer func() (string, error)) {
	r.wg.Go(func() {
		// A call that panics must not hold the others.
		defer func() {
			if recover() != nil {
				return
			}
		}()

		ask := func() (string, error) {
			r.calls.Add(1)
			<-end

			return answer()
		}
		if _, err := r.f.shared(ctx, "key", r.find, ask); err != nil {
			return
		}
	})
	synctest.Wait()
}

// wait starts callers that wait for the first one. A call of one of them gives
// "second". check gets the result of each.
func (r *turnRig) wait(ctx context.Context, callers int, check func(value string, err error)) {
	for range callers {
		r.wg.Go(func() {
			check(r.f.shared(ctx, "key", r.find, func() (string, error) {
				r.calls.Add(1)

				second := "second"
				r.kept.Store(&second)

				return second, nil
			}))
		})
	}

	synctest.Wait()
}

// TestOneWaitingCallerTakesOver ends the call of the first caller. The callers
// that wait share its answer. When the first caller left, one of them runs the
// call and the others wait again.
func TestOneWaitingCallerTakesOver(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		cancel bool
		answer func() (string, error)
		value  string
		err    error
		calls  int64
	}{
		"an answer":                  {false, func() (string, error) { return "first", nil }, "first", nil, 1},
		"a failure":                  {false, func() (string, error) { return "", errAsk }, "", errAsk, 1},
		"a first caller that left":   {true, func() (string, error) { return "", errAsk }, "second", nil, 2},
		"an answer before it left":   {true, func() (string, error) { return "first", nil }, "first", nil, 1},
		"a first caller that panics": {false, func() (string, error) { panic("ask") }, "second", nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The server of the host stays out of the bubble.
			_, f := newReuseHost(t)

			synctest.Test(t, func(t *testing.T) {
				r := &turnRig{f: f, calls: atomic.Int64{}, kept: atomic.Pointer[string]{}, wg: sync.WaitGroup{}}
				end := make(chan struct{})
				ctx, cancel := context.WithCancel(t.Context())

				defer cancel()

				r.lead(ctx, end, tt.answer)
				r.wait(t.Context(), 8, func(value string, err error) {
					if value != tt.value || !errors.Is(err, tt.err) {
						t.Errorf("a waiting caller got %q and %v, want %q and %v", value, err, tt.value, tt.err)
					}
				})

				if tt.cancel {
					cancel()
				}

				close(end)
				r.wg.Wait()

				if got := r.calls.Load(); got != tt.calls {
					t.Errorf("%d calls ran, want %d", got, tt.calls)
				}
			})
		})
	}
}

// TestALateCallerUsesTheAnswer looks for a value just before another turn keeps
// it. The caller then finds it in its own turn and runs no call.
func TestALateCallerUsesTheAnswer(t *testing.T) {
	t.Parallel()

	_, f := newReuseHost(t)
	looks := 0

	got, err := f.shared(t.Context(), "key", func() (string, bool) {
		looks++

		return "kept", looks > 1
	}, func() (string, error) { return "asked", nil })
	if err != nil || got != "kept" {
		t.Fatalf("shared = %q, %v; want the value that another caller kept", got, err)
	}
}

// TestAWaitingCallerCanLeave cancels a caller that waits.
func TestAWaitingCallerCanLeave(t *testing.T) {
	t.Parallel()

	_, f := newReuseHost(t)

	if _, mine := f.join(tokenKey(repoName{owner: "acme", name: "infra"}, levelRead)); !mine {
		t.Fatal("the first caller must run the call")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := f.SharedRepoToken(ctx, "acme/infra"); !errors.Is(err, forge.ErrUnavailable) {
		t.Fatalf("SharedRepoToken of a canceled caller = %v, want ErrUnavailable", err)
	}
}
