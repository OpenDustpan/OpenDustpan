package dustpan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	// slowConnections and slowRead make the lookups of a slow database: a few
	// connections, each of which is busy for the time of one read.
	slowConnections = 4
	slowRead        = 50 * time.Millisecond
	// floodBrowsers is the count of the clients of the flood. They fill the bound
	// of the ends of one address.
	floodBrowsers = mfasvc.WaitingPerAddress + 200
	// glassLimit is the longest end of a break-glass sign-in during the flood.
	glassLimit = 5 * time.Second
	glassID    = "prn-glass"
)

// slowLookups delays each lookup of a passkey as a slow database does.
type slowLookups struct {
	connections chan struct{}
}

func newSlowLookups() slowLookups {
	return slowLookups{connections: make(chan struct{}, slowConnections)}
}

func (s slowLookups) wait() {
	s.connections <- struct{}{}

	<-time.After(slowRead)
	<-s.connections
}

type slowSQLite struct {
	*sqlite.Store

	slow slowLookups
}

func (s slowSQLite) PasskeyByCredentialID(ctx context.Context, id []byte) (mfa.Passkey, error) {
	s.slow.wait()

	return s.Store.PasskeyByCredentialID(ctx, id)
}

type slowPostgres struct {
	*postgres.Store

	slow slowLookups
}

func (s slowPostgres) PasskeyByCredentialID(ctx context.Context, id []byte) (mfa.Passkey, error) {
	s.slow.wait()

	return s.Store.PasskeyByCredentialID(ctx, id)
}

// stackStores is the part of a store that holds the stacks.
type stackStores interface {
	stack.Store
	stack.UpdateStore
	stack.CheckpointStore
	stack.EventStore
}

// floodStore is a store that a server can use for everything.
type floodStore interface {
	stackStores
	namespace.Store
	secret.KeyStore
	workspace.Store
	workspace.StateStore
	inventory.Reader
	passkeyRows
}

// passkeyRows is the part of a store that the test seeds.
type passkeyRows interface {
	mfa.PasskeyStore
	mfasvc.UsedResponses
	mfasvc.PrincipalRecords
	mfasvc.Auditor
	CreatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error
}

// seedGlass stores the break-glass account glassID with a passkey.
func seedGlass(t *testing.T, rows passkeyRows, auth *webauthntest.Authenticator) *webauthntest.Credential {
	t.Helper()

	rp, err := gowebauthn.New(localPublicURL)
	if err != nil {
		t.Fatalf("relying party: %v", err)
	}

	svc, err := mfasvc.New(mfasvc.Config{
		Store: rows, Used: rows, Principals: rows, Lanes: nil, RP: rp, Audit: rows, Now: nil, Log: nil,
		Authorizer: nil, Reach: nil, FreshWindow: nil,
	})
	if err != nil {
		t.Fatalf("passkey service: %v", err)
	}

	at := time.Now().UTC().Truncate(time.Millisecond)

	var entry audit.Entry

	entry.At, entry.Namespace, entry.Subject, entry.Action = at, audit.ServerScope, "test", "server:manage-principals"
	entry.Object, entry.Channel, entry.Kind = principal.Ref(glassID), audit.ChannelAPI, audit.KindChange
	entry.Outcome, entry.SourceIP, entry.UserAgent = audit.OutcomeSuccess, "192.0.2.1", "test"

	err = rows.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: glassID, Subject: "break-glass:glass",
		DisplayName: glassID, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}, entry)
	if err != nil {
		t.Fatalf("create the break-glass account: %v", err)
	}

	cred, err := webauthntest.NewCredential([]byte(glassID), false)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	entry.Action, entry.Subject = "caller:manage-sign-in", glassID
	actor := mfasvc.Actor{
		Entry: entry, PrincipalID: glassID, SessionID: "ses-glass", Caller: nil, SignedInAt: time.Time{}, Fresh: true,
	}
	person := mfa.Person{ID: glassID, Name: glassID, DisplayName: glassID}

	options, err := svc.BeginRegistration(t.Context(), actor, person)
	if err != nil {
		t.Fatalf("begin the registration: %v", err)
	}

	challenge, err := webauthntest.ChallengeOf(options)
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	response, err := auth.Register(cred, webauthntest.For(challenge))
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	if _, err = svc.FinishRegistration(t.Context(), actor, person, "key", response); err != nil {
		t.Fatalf("finish the registration: %v", err)
	}

	return cred
}

// floodClient sends the requests of a passkey sign-in over HTTP.
type floodClient struct {
	http *http.Client
	auth *webauthntest.Authenticator
	url  string
}

// floodAnswer is the answer to a request. cookie is its challenge cookie, or nil.
type floodAnswer struct {
	cookie *http.Cookie
	body   []byte
	status int
}

// post sends body to path with the cookie.
func (c *floodClient) post(ctx context.Context, path, body string, cookie *http.Cookie) (floodAnswer, error) {
	var none floodAnswer

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, strings.NewReader(body))
	if err != nil {
		return none, fmt.Errorf("make the request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	if cookie != nil {
		req.AddCookie(cookie)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return none, fmt.Errorf("send the request: %w", err)
	}

	raw, err := io.ReadAll(res.Body)
	if err = errors.Join(err, res.Body.Close()); err != nil {
		return none, fmt.Errorf("read the answer: %w", err)
	}

	out := floodAnswer{cookie: nil, body: raw, status: res.StatusCode}

	for _, got := range res.Cookies() {
		if got.Name == signinchallenge.Cookie {
			out.cookie = got
		}
	}

	return out, nil
}

// errNoFloodStart reports a start with no challenge.
var errNoFloodStart = errors.New("the start gave no challenge")

// ceremony is a started sign-in with the body of its end.
type ceremony struct {
	cookie *http.Cookie
	body   string
}

// start starts a sign-in and makes the body of its end with cred.
func (c *floodClient) start(ctx context.Context, cred *webauthntest.Credential) (ceremony, error) {
	var none ceremony

	got, err := c.post(ctx, webauthnBeginRoute, "", nil)
	if err != nil {
		return none, err
	}

	if got.status != http.StatusOK || got.cookie == nil {
		return none, fmt.Errorf("%w: status %d: %s", errNoFloodStart, got.status, got.body)
	}

	challenge, err := webauthntest.ChallengeOf(got.body)
	if err != nil {
		return none, fmt.Errorf("challenge: %w", err)
	}

	response, err := c.auth.Assert(cred, webauthntest.For(challenge))
	if err != nil {
		return none, fmt.Errorf("assert: %w", err)
	}

	body, err := json.Marshal(map[string]any{"response": json.RawMessage(response), "reason": "the flood test"})
	if err != nil {
		return none, fmt.Errorf("encode: %w", err)
	}

	return ceremony{cookie: got.cookie, body: string(body)}, nil
}

// foundNoPlace runs a sign-in with cred. It reports whether its end got the answer
// of a full queue.
func (c *floodClient) foundNoPlace(ctx context.Context, cred *webauthntest.Credential) bool {
	in, err := c.start(ctx, cred)
	if err != nil {
		return false
	}

	got, err := c.post(ctx, webauthnFinishRoute, in.body, in.cookie)

	return err == nil && got.status == http.StatusServiceUnavailable &&
		strings.Contains(string(got.body), errcode.MFASignInBusy)
}

// TestKnownBreakGlassPassesAFloodOnASlowDatabase floods the end of the passkey
// sign-in from the address of a break-glass account, over HTTP and on a slow
// database of each kind. More ends wait than one address can have. Each
// break-glass sign-in passes in less than 5 seconds.
func TestKnownBreakGlassPassesAFloodOnASlowDatabase(t *testing.T) {
	t.Parallel()

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "dustpan.db")

		st, err := sqlite.Open(t.Context(), path)
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := st.Close(); closeErr != nil {
				t.Errorf("close the store: %v", closeErr)
			}
		})

		runGlassFlood(t, slowSQLite{Store: st, slow: newSlowLookups()}, st.SettingStore())
	})

	t.Run("postgres", func(t *testing.T) {
		t.Parallel()

		base := os.Getenv(postgresURLEnv)
		if base == "" {
			t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL case")
		}

		st, err := postgres.Open(t.Context(), isolatedPostgresURL(t, base))
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}

		t.Cleanup(st.Close)

		runGlassFlood(t, slowPostgres{Store: st, slow: newSlowLookups()}, st.SettingStore())
	})
}

// runGlassFlood runs the flood on a server with the store st.
func runGlassFlood(t *testing.T, st floodStore, settings setting.Store) {
	t.Helper()

	auth := webauthntest.New("dustpan.example", localPublicURL)
	glass := seedGlass(t, st, auth)
	ln := openTestListener(t)

	srv, err := dustpan.NewServer(append(builtinServerOptions(t),
		dustpan.WithNamespaceStore(st), dustpan.WithStackStore(st), dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st), dustpan.WithEventStore(st), dustpan.WithSecretKeyStore(st),
		dustpan.WithWorkspaceStore(st), dustpan.WithStateStore(st), dustpan.WithInventoryReader(st),
		dustpan.WithSettings(settings, session.SettingDeclarations(), nil),
		dustpan.WithPublicURL(localPublicURL), dustpan.WithListener(ln),
	)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := runServer(ctx, srv)

	t.Cleanup(func() {
		cancel()

		if runErr := <-done; runErr != nil {
			t.Errorf("run: %v", runErr)
		}
	})

	transport := &http.Transport{MaxIdleConnsPerHost: floodBrowsers}
	t.Cleanup(transport.CloseIdleConnections)

	client := &floodClient{
		http: &http.Client{Transport: transport, CheckRedirect: nil, Jar: nil, Timeout: 0},
		auth: auth, url: "http://" + ln.Addr().String(),
	}

	startFlood(t, client)

	for n := range 5 {
		in, startErr := client.start(t.Context(), glass)
		if startErr != nil {
			t.Fatalf("break-glass start %d: %v", n+1, startErr)
		}

		begin := time.Now()

		got, postErr := client.post(t.Context(), webauthnFinishRoute, in.body, in.cookie)
		if took := time.Since(begin); postErr != nil || got.status >= http.StatusBadRequest || took >= glassLimit {
			t.Errorf("break-glass sign-in %d: status %d after %s (%v): %s", n+1, got.status, took, postErr, got.body)
		} else {
			t.Logf("break-glass sign-in %d: status %d after %s", n+1, got.status, took.Round(time.Millisecond))
		}
	}
}

// startFlood sends ends with an unknown passkey from floodBrowsers clients until
// the test ends. It returns when the first one got no place.
func startFlood(t *testing.T, client *floodClient) {
	t.Helper()

	stranger, err := webauthntest.NewCredential([]byte("prn-stranger"), false)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	var (
		flood sync.WaitGroup
		once  sync.Once
	)

	full := make(chan struct{})

	ctx, stop := context.WithCancel(t.Context())

	t.Cleanup(func() {
		stop()
		flood.Wait()
	})

	for range floodBrowsers {
		flood.Go(func() {
			for ctx.Err() == nil {
				if client.foundNoPlace(ctx, stranger) {
					once.Do(func() { close(full) })
				}
			}
		})
	}

	select {
	case <-full:
	case <-time.After(time.Minute):
		t.Fatal("no end of the flood got 503 in a minute, so the flood did not fill the queue")
	}
}
