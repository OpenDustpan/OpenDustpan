//go:build e2e

package e2e

import (
	"context"
	"crypto/x509"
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
}

// NewGitHostFakeWithWorker starts a fake whose environment also runs a worker. The
// fake keeps the real time, as the worker does: the worker refuses a token that is
// about to expire.
func NewGitHostFakeWithWorker(tb testing.TB) *GitHostFake {
	tb.Helper()

	return startGitHostFake(tb, time.Now, true)
}

// NewGitHostFake starts the fake. It stops when the test ends.
func NewGitHostFake(tb testing.TB) *GitHostFake {
	tb.Helper()

	return startGitHostFake(tb, nil, false)
}

// NewGitHostFakeInRealTime is NewGitHostFake with the real time, so that the
// server and git accept the expiry of its tokens.
func NewGitHostFakeInRealTime(tb testing.TB) *GitHostFake {
	tb.Helper()

	return startGitHostFake(tb, time.Now, false)
}

// startGitHostFake starts the fake with the clock now. Nil means the clock of the
// fake. worker makes its environment run a worker too.
func startGitHostFake(tb testing.TB, now func() time.Time, worker bool) *GitHostFake {
	tb.Helper()

	return &GitHostFake{worker: worker, fake: githubfake.New(tb, githubfake.Config{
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
		Permissions:   nil,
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

	gitHostFakes.Store(tb, fake)
	tb.Cleanup(func() { gitHostFakes.Delete(tb) })

	// The writes of the registration and of an installation need a console
	// session with a recent sign-in.
	return NewEnvWithRealTimeSignIn(ctx, tb, NoCLI(), store)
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
