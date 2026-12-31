//go:build e2e

package e2e

import (
	"context"
	"crypto/x509"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e/githubfake"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/forge"
)

const (
	// GitHostAppID is the ID of the app that the fake knows.
	GitHostAppID = githubfake.DefaultAppID
	// GitHostInstallationID is the ID of the installation that the fake knows.
	GitHostInstallationID = githubfake.DefaultInstallationID
)

// e2eCheckBudget is the number of checks for each installation in a minute
// that the scenario can make.
const e2eCheckBudget = 1000

// GitHostFake is a fake GitHub API on a TLS test server, the one of package
// githubfake. It holds the key of one app, verifies the JWT of each request
// with it, and knows one installation. It makes no call to the real GitHub.
type GitHostFake struct {
	fake *githubfake.Fake
	// worker makes the environment of the fake run a worker too.
	worker bool
	// loops makes the server run its background work, for example the delivery of an
	// edit.
	loops bool
}

// NewGitHostFakeWithWorker starts a fake whose environment also runs a worker. The
// fake keeps the real time, as the worker does: the worker refuses a token that is
// about to expire.
func NewGitHostFakeWithWorker(tb testing.TB) *GitHostFake {
	tb.Helper()

	fake := NewGitHostFakeInRealTime(tb)
	fake.worker = true
	return fake
}

// NewGitHostFake starts the fake. It stops when the test ends.
func NewGitHostFake(tb testing.TB) *GitHostFake {
	tb.Helper()

	return startGitHostFake(tb, nil, nil)
}

// NewWritableGitHostFake is NewGitHostFake with an app that can write commits and
// pull requests. It has the real time, because the server compares the time of a
// commit and of a merge with its clock. The server of its env also runs the background
// work.
func NewWritableGitHostFake(tb testing.TB) *GitHostFake {
	tb.Helper()

	fake := startGitHostFake(tb, map[string]string{"contents": "write", "metadata": "read", "pull_requests": "write"},
		time.Now)
	fake.loops = true

	return fake
}

// NewGitHostFakeInRealTime is NewGitHostFake with the real time, so that the
// server and git accept the expiry of its tokens.
func NewGitHostFakeInRealTime(tb testing.TB) *GitHostFake {
	tb.Helper()

	return startGitHostFake(tb, nil, time.Now)
}

// startGitHostFake starts the fake with the permissions and the clock now. Nil
// permissions are the ones of a read-only app. Nil means the clock of the fake.
func startGitHostFake(tb testing.TB, permissions map[string]string, now func() time.Time) *GitHostFake {
	tb.Helper()

	return &GitHostFake{worker: false, loops: false, fake: githubfake.New(tb, githubfake.Config{
		AppID:          "",
		AppSlug:        "",
		InstallationID: "",
		Owner:          githubfake.Account{ID: 0, Login: ""},
		User: githubfake.Account{
			ID:    0,
			Login: "",
		},
		UserToken:     "",
		ClassicToken:  false,
		Permissions:   permissions,
		ContentsLimit: 0,
		Key:           nil,
		Now:           now,
		WebhookClient: nil,
	})}
}

// URL is the API address of the fake: an https address on the loopback.
func (g *GitHostFake) URL() string { return g.fake.URL() }

// PrivateKeyPEM is the private key of the fake app, as GitHub gives it.
func (g *GitHostFake) PrivateKeyPEM() string { return g.fake.PrivateKeyPEM() }

// Calls is the number of requests that the fake answered.
func (g *GitHostFake) Calls() int { return g.fake.Calls() }

// Events returns the fake as a sender of webhook deliveries: it signs the
// events and sends them to a receiver. It holds the same app and installation as
// the API of the fake.
func (g *GitHostFake) Events() *githubfake.Fake { return g.fake }

// DeliverWebhook sends d to path of the server of env, as GitHub does, with the
// client of env, which trusts the certificate of the server. A status that is
// not a success is a result, not an error.
func (e *Env) DeliverWebhook(
	ctx context.Context, tb testing.TB, fake *GitHostFake, path string, d githubfake.Delivery,
) githubfake.Sent {
	tb.Helper()

	sent, err := fake.fake.SendVia(ctx, e.client, e.URL+path, d)
	if err != nil {
		tb.Fatalf("deliver %s: %v", path, err)
	}

	return sent
}

func (g *GitHostFake) certPool() *x509.CertPool { return g.fake.CertPool() }

// gitHostFakes maps a test to its fake, so that the in-process server of that
// test trusts the fake and may reach the loopback.
var gitHostFakes sync.Map //nolint:gochecknoglobals // Test registry, keyed by the test.

// fakeOf returns the fake that the registry holds. The registry holds nothing else.
func fakeOf(v any) *GitHostFake {
	fake, ok := v.(*GitHostFake)
	if !ok {
		return nil
	}

	return fake
}

// NewEnvWithGitHost starts a server as NewEnv does, with the Git host routes
// on, the loopback allowed for Git host connections, and the certificate of
// fake trusted. The server binary variant is not supported.
func NewEnvWithGitHost(ctx context.Context, tb testing.TB, store Store, fake *GitHostFake) *Env {
	tb.Helper()

	return NewEnvWithGitHostAndCLI(ctx, tb, NoCLI(), store, fake)
}

// NewEnvWithGitHostAndCLI starts a server as NewEnvWithGitHost does, for the tool
// cli. With a fake of NewGitHostFakeWithWorker, a second server with the worker
// component runs on the same stores, as in an installation with split components.
// So the operations of the server run: the worker gets the code of a job.
func NewEnvWithGitHostAndCLI(ctx context.Context, tb testing.TB, cli Install, store Store, fake *GitHostFake) *Env {
	tb.Helper()

	gitHostFakes.Store(tb, fake)
	tb.Cleanup(func() { gitHostFakes.Delete(tb) })

	return NewEnvWithRealTimeSignIn(ctx, tb, cli, store)
}

// startGitHostWorker runs a server with the options opts and the worker component
// alone until the test ends, when the fake of tb asks for one.
func startGitHostWorker(ctx context.Context, tb testing.TB, opts []dustpan.Option) {
	tb.Helper()

	v, found := gitHostFakes.Load(tb)
	if fake := fakeOf(v); !found || fake == nil || !fake.worker {
		return
	}

	parts, err := dustpan.ParseComponents(string(dustpan.ComponentWorker))
	if err != nil {
		tb.Fatalf("parse components: %v", err)
	}

	srv, err := dustpan.NewServer(slices.Concat(opts, []dustpan.Option{
		dustpan.WithComponents(parts), dustpan.WithListenAddr("127.0.0.1:0"),
	})...)
	if err != nil {
		tb.Fatalf("new worker: %v", err)
	}

	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan error, 1)

	go func() { done <- srv.Run(runCtx) }()

	tb.Cleanup(func() {
		stop()

		if runErr := <-done; runErr != nil {
			tb.Errorf("run the worker: %v", runErr)
		}
	})
}

// gitHostOptions returns the options that make the Git host store of the
// in-process server of tb use the fake of tb, or nil when tb has no fake.
func gitHostOptions(tb testing.TB) []dustpan.Option {
	tb.Helper()

	var opts []dustpan.Option

	v, found := gitHostFakes.Load(tb)
	if !found {
		return opts
	}

	if fake := fakeOf(v); fake != nil {
		opts = append(opts,
			dustpan.WithGitHostLoopbackForTests(),
			// The scenario checks one connection many times in a second.
			dustpan.WithGitHostCheckLimits(forge.CheckLimits{
				PerConnection: time.Nanosecond, PerInstallation: e2eCheckBudget, PerApp: e2eCheckBudget,
				Window: time.Minute,
			}),
			dustpan.WithGitHostRootCAs(fake.certPool()),
		)
	}

	return opts
}

// runsLoops reports whether the server of tb runs its background work.
func runsLoops(tb testing.TB) bool {
	tb.Helper()

	v, found := gitHostFakes.Load(tb)
	if !found {
		return false
	}

	fake, ok := v.(*GitHostFake)

	return ok && fake.loops
}

// loopsListener returns a listener for Server.Run when the server of tb runs its
// background work, or nil. The CLI and the steps use the test server, not this address.
func loopsListener(ctx context.Context, tb testing.TB) net.Listener {
	tb.Helper()

	if !runsLoops(tb) {
		return nil
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen for the background work: %v", err)
	}

	return ln
}

// runServer runs srv until the test ends. Server.Run starts the background work.
func runServer(ctx context.Context, tb testing.TB, srv *dustpan.Server) {
	tb.Helper()

	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan error, 1)

	go func() { done <- srv.Run(runCtx) }()

	tb.Cleanup(func() {
		stop()

		if err := <-done; err != nil {
			tb.Errorf("run the server: %v", err)
		}
	})
}
