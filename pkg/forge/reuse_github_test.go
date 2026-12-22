package forge_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/forge/github"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// appHost is a GitHub host that serves each installation of one app. It counts
// the calls that the key of the app signs.
type appHost struct {
	srv *httptest.Server
	rig *rig

	mu     sync.Mutex
	reads  int
	mints  int
	refuse bool
}

func (h *appHost) serve(w http.ResponseWriter, r *http.Request) {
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
		// A call with an installation token: the key does not sign it.
	}

	w.Header().Set("Content-Type", "application/json")

	switch {
	case h.refuse:
		w.WriteHeader(http.StatusUnauthorized)
	case mint:
		h.token(w, r)
	case app:
		writeBody(w, `{"account":{"id":7,"login":"acme"},"permissions":{"contents":"read"}}`)
	default:
		writeBody(w, `{"sha":"`+strings.Repeat("a", 40)+
			`","commit":{"committer":{"date":"2023-01-01T00:00:00Z"}}}`)
	}
}

func writeBody(w http.ResponseWriter, body string) {
	if _, err := io.WriteString(w, body); err != nil {
		return
	}
}

// token answers a token for what the request asks, with a life of one hour.
func (h *appHost) token(w http.ResponseWriter, r *http.Request) {
	var ask struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}

	if json.NewDecoder(r.Body).Decode(&ask) != nil || len(ask.Repositories) != 1 {
		w.WriteHeader(http.StatusBadRequest)

		return
	}

	answer, err := json.Marshal(map[string]any{
		"token": "token-" + strconv.Itoa(h.mints), "permissions": ask.Permissions,
		"repository_selection": "selected",
		"repositories":         []map[string]string{{"name": ask.Repositories[0]}},
		"expires_at":           time.UnixMilli(h.rig.clock.Load()).Add(time.Hour).UTC().Format(time.RFC3339),
	})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	writeBody(w, string(answer))
}

func (h *appHost) setRefuse(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.refuse = on
}

// signedCalls counts the calls that the key of an app signed.
type signedCalls struct{ reads, mints int }

// signed returns the reads of an installation and the token requests.
func (h *appHost) signed() signedCalls {
	h.mu.Lock()
	defer h.mu.Unlock()

	return signedCalls{reads: h.reads, mints: h.mints}
}

// wantSigned checks the number of the calls that the key of the app signed.
func (h *appHost) wantSigned(t *testing.T, reads, mints int) {
	t.Helper()

	if got := h.signed(); got.reads != reads || got.mints != mints {
		t.Fatalf("the app signed %d reads of the installation and %d token requests, want %d and %d",
			got.reads, got.mints, reads, mints)
	}
}

// newAppRig returns a rig with the GitHub adapter and the default budget of
// the app, registered at an appHost.
func newAppRig(t *testing.T) (*rig, *appHost) {
	t.Helper()

	r := newRig(t)
	host := &appHost{srv: nil, rig: r, mu: sync.Mutex{}, reads: 0, mints: 0, refuse: false}
	host.srv = httptest.NewTLSServer(http.HandlerFunc(host.serve))
	t.Cleanup(host.srv.Close)

	pool := x509.NewCertPool()
	pool.AddCert(host.srv.Certificate())

	now := func() time.Time { return time.UnixMilli(r.clock.Load()) }

	opener, err := github.NewOpener(github.Config{
		TLS: tlspolicy.Policy{}, Rules: egress.Rules{Allow: nil, LoopbackForTests: true}, RootCAs: pool, Now: now,
		Prover: nil, AppBudget: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(opener.CloseIdleConnections)

	r.svc, err = forge.NewService(forge.Config{
		Store: r.store, Namespaces: r.ns, Secrets: r.sealer, Audit: r.audit, Openers: []forge.Opener{opener},
		CheckURL: func(string) error { return nil }, OnAuditFailure: nil, CheckLimits: nil, OnRefused: nil, Logger: nil,
		EventPlanners: nil, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	in := registrationInput()
	in.BaseURL = host.srv.URL
	in.PrivateKey = pem.EncodeToMemory(
		&pem.Block{Type: "RSA PRIVATE KEY", Headers: nil, Bytes: x509.MarshalPKCS1PrivateKey(key)},
	)

	if _, err = r.svc.PutRegistration(t.Context(), callerEntry(), forge.KindGitHub, in, 0); err != nil {
		t.Fatal(err)
	}

	return r, host
}

// fetch opens the connection id of ns once and asks for the token of the server
// for the git protocol, as the source fetch does.
func (r *rig) fetch(t *testing.T, ns namespace.Name, id, repo string) error {
	t.Helper()

	f, err := r.svc.Open(t.Context(), callerEntry(), ns, id)
	if err != nil {
		return err
	}

	_, err = f.SharedRepoToken(t.Context(), repo)

	return err
}

// step opens the connection id of ns once and asks for a token of its own, as
// the credentials of a step do.
func (r *rig) step(t *testing.T, ns namespace.Name, id, repo string) (string, error) {
	t.Helper()

	f, err := r.svc.Open(t.Context(), callerEntry(), ns, id)
	if err != nil {
		return "", err
	}

	tok, err := f.RepoToken(t.Context(), repo)

	return string(tok.Value), err
}

// head opens the connection id of acme once and reads the head of main.
func (r *rig) head(t *testing.T, id string) error {
	t.Helper()

	f, err := r.svc.Open(t.Context(), callerEntry(), "acme", id)
	if err != nil {
		return err
	}

	_, err = f.Head(t.Context(), "acme/infra", "main")

	return err
}

// TestSixtyUsesInAMinuteSignTwoCalls uses one connection 60 times in a minute.
// The app signs one read of the installation and one token request, and every use
// passes.
func TestSixtyUsesInAMinuteSignTwoCalls(t *testing.T) {
	t.Parallel()

	for name, use := range map[string]func(t *testing.T, r *rig, id string) error{
		"a source fetch": func(t *testing.T, r *rig, id string) error {
			t.Helper()

			return r.fetch(t, "acme", id, "acme/infra")
		},
		"a read": func(t *testing.T, r *rig, id string) error {
			t.Helper()

			return r.head(t, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, host := newAppRig(t)
			r.assign(t, "101", "acme")
			id := r.connect(t, "acme", "101").Record.ID
			failed := 0

			var first error

			for range 60 {
				if err := use(t, r, id); err != nil {
					failed++

					first = errors.Join(first, err)
				}

				r.advance(900 * time.Millisecond)
			}

			if failed > 0 {
				got := host.signed()
				t.Fatalf("%d of 60 uses failed after %d signed calls: %v",
					failed, got.reads+got.mints, strings.Split(fmt.Sprint(first), "\n")[0])
			}

			host.wantSigned(t, 1, 1)
		})
	}
}

// TestFortyWorkspacesOnOneConnection starts the jobs of 40 workspaces of one
// repository at the same time, as a drift schedule does. The server fetches and
// reads with one token. Each job asks for the credentials of one step, and no
// two steps get the same token.
func TestFortyWorkspacesOnOneConnection(t *testing.T) {
	t.Parallel()

	r, host := newAppRig(t)
	r.assign(t, "101", "acme")
	id := r.connect(t, "acme", "101").Record.ID
	tokens := make([]string, 40)

	var wg sync.WaitGroup

	for i := range tokens {
		wg.Go(func() {
			if err := r.fetch(t, "acme", id, "acme/infra"); err != nil {
				t.Errorf("fetch: %v", err)
			}

			if err := r.head(t, id); err != nil {
				t.Errorf("head: %v", err)
			}
		})
	}

	wg.Wait()

	for i := range tokens {
		wg.Go(func() {
			var err error
			if tokens[i], err = r.step(t, "acme", id, "acme/infra"); err != nil {
				t.Errorf("step: %v", err)
			}
		})
	}

	wg.Wait()

	// One token for the server, and one for each step.
	host.wantSigned(t, 1, 1+len(tokens))
	slices.Sort(tokens)

	if n := len(slices.Compact(tokens)); n != len(tokens) || tokens[0] == "" {
		t.Fatalf("%d steps got %d tokens, want one for each", len(tokens), n)
	}
}

// TestAKeptTokenEndsBeforeItExpires reads through one connection until the
// token is near its end.
func TestAKeptTokenEndsBeforeItExpires(t *testing.T) {
	t.Parallel()

	r, host := newAppRig(t)
	r.assign(t, "101", "acme")
	id := r.connect(t, "acme", "101").Record.ID

	for _, step := range []struct {
		wait         time.Duration
		reads, mints int
	}{{0, 1, 1}, {49 * time.Minute, 1, 1}, {time.Minute, 2, 2}, {49 * time.Minute, 2, 2}} {
		r.advance(step.wait)

		if err := r.head(t, id); err != nil {
			t.Fatal(err)
		}

		host.wantSigned(t, step.reads, step.mints)
	}
}

// TestA401DropsTheKeptForge refuses the credential once. The next Open starts
// with no owner and no token.
func TestA401DropsTheKeptForge(t *testing.T) {
	t.Parallel()

	r, host := newAppRig(t)
	r.assign(t, "101", "acme")
	id := r.connect(t, "acme", "101").Record.ID

	if err := r.head(t, id); err != nil {
		t.Fatal(err)
	}

	host.setRefuse(true)

	if err := r.head(t, id); !errors.Is(err, forge.ErrAuth) {
		t.Fatalf("a refused read = %v, want ErrAuth", err)
	}

	host.wantSigned(t, 1, 1)
	host.setRefuse(false)

	if err := r.head(t, id); err != nil {
		t.Fatal(err)
	}

	host.wantSigned(t, 2, 2)
}
