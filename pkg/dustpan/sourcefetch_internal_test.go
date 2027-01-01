package dustpan

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// oneJob is a job store with one job.
type oneJob struct{ j *job.Job }

func (o oneJob) Get(context.Context, job.ID) (job.Job, error) { return *o.j, nil }

// mode is an installation with a fixed state.
type mode maintenance.State

func (m mode) GetState(context.Context) (maintenance.State, error) { return maintenance.State(m), nil }

func (mode) SetState(context.Context, maintenance.State) error { return maintenance.ErrUnavailable }

func (mode) SetStateIf(context.Context, maintenance.State, maintenance.State) error {
	return maintenance.ErrUnavailable
}

func (mode) EnterMaintenance(context.Context) (int64, error) { return 0, maintenance.ErrUnavailable }

func (mode) MoveBack(context.Context, int64) error { return maintenance.ErrUnavailable }

func (mode) LeaveMaintenance(context.Context) error { return maintenance.ErrUnavailable }

// TestSourceFetchSettings proves that a fetch has the address rules, the TLS policy and the
// root certificates of the other calls to the Git host, and that its runner waits in
// maintenance mode and reports to the worker state.
func TestSourceFetchSettings(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	cfg.gitHost.allow = []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")}
	cfg.gitHost.cas = x509.NewCertPool()
	cfg.watch = newWorkerWatch(cfg)

	var err error
	if cfg.tlsPolicy, err = tlspolicy.New(false, []string{"git.example.com:443"}); err != nil {
		t.Fatal(err)
	}

	rules, err := gitHostRules(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var svc services

	git := sourceGitConfig(cfg, svc, rules, nil, nil)
	if !slices.Equal(git.Rules.Allow, cfg.gitHost.allow) || git.Rules.LoopbackForTests ||
		git.RootCAs != cfg.gitHost.cas || !reflect.DeepEqual(git.TLS, cfg.tlsPolicy) {
		t.Errorf("the git client has %+v, %v, want the settings of the Git host", git.Rules, git.TLS)
	}

	var kind durable.KindSpec

	runner := sourceRunnerConfig(cfg, kind)
	if _, tracked := runner.Store.(trackingOps); !tracked {
		t.Errorf("the store of the runner is %T, want one that reports to the worker state", runner.Store)
	}

	if !runner.Deferred(fmt.Errorf("a write: %w", maintenance.ErrInMaintenance)) ||
		runner.Deferred(source.ErrFetchFailed) {
		t.Error("the runner must wait in maintenance mode only")
	}
}

// TestSourceGetterRefusesAJobOfAnotherNamespace sends such an input straight to the
// getter, as if the start of the job had written it.
func TestSourceGetterRefusesAJobOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	var j job.Job

	j.NamespaceID = "ns-other"
	g := sourceGetter{jobs: oneJob{j: &j}, modes: mode(maintenance.StateNormal), git: nil, now: time.Now}

	got, err := g.of(t.Context(), source.FetchInput{NamespaceID: "ns-acme", Snapshot: "", Job: ""})
	if got != nil || !errors.Is(err, source.ErrFetchFailed) {
		t.Errorf("of = %v, %v; want a refusal", got, err)
	}
}
