package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/forgelink"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/runner"
)

// writeBackLoops is how many deliver phases one instance runs at a time. A
// phase waits while its Git host does not answer, so one loop would hold back
// the edits of the other namespaces.
const writeBackLoops = 4

// The Git host whose no-reply addresses the server can make: the host name of a
// linked account and the host name of its API.
const (
	githubHost    = "github.com"
	githubAPIHost = "api.github.com"
)

// githubLogin is a login of github.com, also of a managed user.
var githubLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

// newWriteBackExecutor builds the executor of write-back jobs. It returns false
// when the server lacks a part that a write-back needs: the job store, the
// durable store, the runner pools, the claimer, the Git host service or the
// recorder of jobs. The server then starts no write-back job.
func newWriteBackExecutor(svc services, cfg *settings) (*writebacksvc.Service, bool, error) {
	if lacksWriteBackPorts(svc, cfg) {
		return nil, false, nil
	}

	state, hasState := cfg.namespaceStore.(maintenance.Store)
	log, hasAudit := cfg.namespaceStore.(job.DenialAuditor)
	people := principalStoreOf(cfg)

	if !hasState || !hasAudit || people == nil {
		return nil, false, errWriteBackPorts
	}

	var deps sessionDeps

	err := deps.setRecorder(cfg, svc, runnerapi.NewApplyClaimGate(cfg.jobStore, cfg.durableStore, nil, cfg.now))
	if err != nil || deps.recorder == nil {
		return nil, false, err
	}

	claiming, err := newJobClaimer(cfg, svc, nil)
	if err != nil {
		return nil, false, err
	}

	claimer, ok := claiming.claimer.(writebacksvc.Claimer)
	if !ok {
		return nil, false, errWriteBackClaimer
	}

	logger := cfg.logger
	if logger == nil {
		logger = slog.Default()
	}

	var links forgelink.Store
	if store, ok := cfg.namespaceStore.(forgeLinkStore); ok {
		links = store.ForgeLinks()
	}

	executor, err := writebacksvc.New(writebacksvc.Config{
		Claimer: claimer, Recorder: deps.recorder,
		OpenHost: func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (writebacksvc.Host, error) {
			return svc.forgeSvc.Open(ctx, e, ns, id)
		},
		Ready:  func(ctx context.Context) error { return readyForWork(ctx, state) },
		Pools:  writeBackPools{pools: cfg.runners},
		People: writeBackPeople{people: people, links: links, hosts: cfg.gitHost.store},
		Audit:  log, Owner: cfg.instanceID, PollEvery: 0, Wait: nil, Now: cfg.now, Logger: logger,
	})
	if err != nil {
		return nil, false, fmt.Errorf("write-back executor: %w", err)
	}

	return executor, true, nil
}

// lacksWriteBackPorts reports whether the server lacks a part that a write-back
// needs.
func lacksWriteBackPorts(svc services, cfg *settings) bool {
	return cfg.jobStore == nil || cfg.durableStore == nil || cfg.runners == nil || cfg.jobClaimer == nil ||
		svc.namespaces == nil || svc.forgeSvc == nil
}

// readyForWork is takesWrites for a worker that waits in maintenance mode: it
// then returns durable.ErrNoWork.
func readyForWork(ctx context.Context, state maintenance.Store) error {
	err := takesWrites(ctx, state)
	if errors.Is(err, maintenance.ErrInMaintenance) {
		return fmt.Errorf("%w: %w", durable.ErrNoWork, err)
	}

	return err
}

// writeBackPools implements writebacksvc.Pools over the runner pools.
type writeBackPools struct{ pools runner.PoolStore }

// RequireJobPool implements writebacksvc.Pools. A namespace with more than one
// pool for jobs passes: a write-back runs in the server, so it picks no pool.
func (p writeBackPools) RequireJobPool(ctx context.Context, ns namespace.Name) error {
	pools, err := p.pools.Pools(ctx, ns)
	if err != nil {
		return fmt.Errorf("pools of %s: %w", ns, err)
	}

	// Defense in depth: the store lists the pools of ns only. This check stays
	// so that a pool of a different namespace never counts.
	if !slices.ContainsFunc(pools, func(pl runner.Pool) bool {
		return pl.Namespace == ns && pl.Purpose == runner.PurposeJobs
	}) {
		return fmt.Errorf("%w: the namespace has no runner pool for jobs", runner.ErrPoolRequired)
	}

	return nil
}

// writeBackPeople implements writebacksvc.People over the principals and their
// linked Git host accounts. links may be nil: no commit then has an address.
type writeBackPeople struct {
	people principal.RecordStore
	links  forgelink.Store
	hosts  forge.Store
}

// Starter implements writebacksvc.People. The address is the no-reply address
// of the linked github.com account, which hides the private address of the
// person.
func (p writeBackPeople) Starter(
	ctx context.Context, ns namespace.Name, connection, principalID string,
) (writebacksvc.Starter, error) {
	var s writebacksvc.Starter

	if principalID == "" {
		return s, nil
	}

	rec, err := p.people.GetPrincipal(ctx, principalID)
	if errors.Is(err, principal.ErrNotFound) {
		return s, nil
	}

	if err != nil {
		return s, fmt.Errorf("read the principal: %w", err)
	}

	s.Name = rec.DisplayName

	onGitHub, err := p.onGitHub(ctx, ns, connection)
	if err != nil || !onGitHub {
		return s, err
	}

	links, err := p.links.LinksOf(ctx, principalID)
	if err != nil {
		return s, fmt.Errorf("read the linked accounts: %w", err)
	}

	for i := range links {
		if a := noReplyAddress(&links[i], principalID); a != "" {
			s.Address = a

			break
		}
	}

	return s, nil
}

// onGitHub reports whether the connection is on github.com. The ID in a no-reply
// address is an ID of github.com, so on a different host it would name a
// different person.
func (p writeBackPeople) onGitHub(ctx context.Context, ns namespace.Name, connection string) (bool, error) {
	if p.links == nil || p.hosts == nil {
		return false, nil
	}

	conn, err := p.hosts.GetConnection(ctx, ns, connection)
	if err != nil {
		return false, fmt.Errorf("read the connection: %w", err)
	}

	reg, err := p.hosts.GetRegistration(ctx, conn.Kind)
	if err != nil {
		return false, fmt.Errorf("read the registration: %w", err)
	}

	return conn.Kind == forge.KindGitHub && isGitHubAPI(reg.BaseURL), nil
}

// isGitHubAPI reports whether base is an address of the API of github.com.
func isGitHubAPI(base string) bool {
	u, err := url.Parse(base)

	return err == nil && u != nil && u.Scheme == "https" && u.Host == githubAPIHost
}

// noReplyAddress returns the no-reply address of the account of l, or an empty
// text for an account that is not a github.com account of the principal.
func noReplyAddress(l *forgelink.Link, principalID string) string {
	// Defense in depth: the store returns the links of the principal, and it
	// checks each link. These checks stay so that a commit never names a
	// different person, and so that no text of a row adds a line to a commit.
	if l.Principal != principalID || l.Account.Kind != forge.KindGitHub || l.Account.Host != githubHost ||
		!forge.ValidNumericID(l.Account.ID) || !githubLogin.MatchString(l.Login) {
		return ""
	}

	return l.Account.ID + "+" + l.Login + "@users.noreply.github.com"
}

// newWriteBackPlanner returns the planner of the job service with the path of a
// write-back, and the executor, which is nil on a server that starts no
// write-back.
func newWriteBackPlanner(svc services, cfg *settings) (editPlanner, *writebacksvc.Service, error) {
	p := editPlanner{
		runner:   newJobPlanner(cfg),
		settings: settingsPlanner{base: jobPlanner{pools: nil, connections: nil}, settings: nil, connections: nil},
		pools:    writeBackPools{pools: cfg.runners}, base: nil,
	}

	// Without the settings of units, nothing gives the branch of an edit.
	fromSettings, ok := p.runner.(settingsPlanner)
	if !ok {
		return p, nil, nil
	}

	executor, ok, err := newWriteBackExecutor(svc, cfg)
	if err != nil || !ok || executor == nil {
		return p, nil, err
	}

	p.settings, p.base = fromSettings, executor.Base

	return p, executor, nil
}

// editPlanner is the job.Planner that plans a write-back, and gives each other
// request to runner. The settings of the unit give the code location, the files
// and the delivery of a write-back, never the request.
type editPlanner struct {
	runner   job.Planner
	settings settingsPlanner
	pools    writeBackPools
	// base returns the base commit of a new job, or is nil on a server that
	// starts no write-back.
	base func(ctx context.Context, spec *job.Spec) (string, error)
}

// Plan implements job.Planner.
func (p editPlanner) Plan(ctx context.Context, unit identity.Object, req *job.StartRequest) (job.Spec, error) {
	var none job.Spec

	if len(req.Edits) == 0 && req.Executor != job.ExecutorWriteBack {
		return p.runner.Plan(ctx, unit, req)
	}

	err := checkEditRequest(req)
	if err != nil {
		return none, err
	}

	if p.base == nil {
		return none, fmt.Errorf("%w: this server has no Git host service for a write-back", job.ErrUnsupported)
	}

	err = p.pools.RequireJobPool(ctx, unit.Namespace())
	if err != nil {
		return none, err
	}

	spec, err := p.fromSettings(ctx, unit, req)
	if err != nil {
		return none, err
	}

	spec.Location.Revision, err = p.base(ctx, &spec)
	if err != nil {
		return none, err
	}

	return spec, nil
}

// fromSettings returns the spec of the write-back with no base commit.
func (p editPlanner) fromSettings(
	ctx context.Context, unit identity.Object, req *job.StartRequest,
) (job.Spec, error) {
	var none job.Spec

	eff, err := p.settings.effectiveFor(ctx, unit, job.Location{
		Connection: "", Repository: "", Ref: "", Directory: "", Revision: "",
	})
	if err != nil {
		return none, err
	}

	filled := *req
	source := fillLocation(&filled, eff)
	loc := filled.Location

	if loc.Connection == "" || loc.Repository == "" || loc.Ref == "" {
		return none, fmt.Errorf("%w: set the connection, the repository and the branch of codeLocation in the "+
			"settings of the unit", job.ErrUnsupported)
	}

	err = p.settings.base.checkLocation(ctx, unit.Namespace(), loc)
	if err != nil {
		return none, err
	}

	for i := range req.Edits {
		if !slices.Contains(eff.Files.Value, req.Edits[i].Path) {
			return none, fmt.Errorf(
				"%w: the file %d of the edits is not in writeBack.files of the settings of the unit",
				job.ErrInvalid,
				i+1,
			)
		}
	}

	return job.Spec{
		Unit: unit, Operation: req.Operation, Purpose: req.Purpose, Executor: job.ExecutorWriteBack,
		Location: loc, LocationSource: source, Steps: nil, Pool: "", Profiles: nil, Edits: req.Edits,
		Delivery: eff.Delivery.Value, Defaulted: nil, RefProtected: false,
	}, nil
}

// checkEditRequest refuses a write-back request that names what the settings of
// the unit give, or that is not a write-back.
//
// Defense in depth: the route refuses these fields in the body. This check stays
// so that a new caller of the job service cannot send a push to a different
// branch, repository or connection.
func checkEditRequest(req *job.StartRequest) error {
	switch {
	case len(req.Edits) == 0:
		return fmt.Errorf("%w: a write-back needs edits", job.ErrInvalid)
	case req.Executor != "" && req.Executor != job.ExecutorWriteBack:
		return fmt.Errorf("%w: edits are for a write-back, not for %s", job.ErrInvalid, req.Executor)
	case req.Operation != job.OperationApply || req.Purpose != "":
		return fmt.Errorf("%w: a write-back has the operation %s", job.ErrInvalid, job.OperationApply)
	case !req.Location.IsZero() || req.Pool != "" || req.Delivery != "" || len(req.RequiredLabels) > 0:
		return fmt.Errorf("%w: the settings of the unit give the branch and the delivery of a write-back, and "+
			"it runs on no runner", job.ErrInvalid)
	default:
		return nil
	}
}

var errWriteBackPorts = errors.New("write-back: the namespace store has no audit log, no principals or no state " +
	"of the installation")

// errWriteBackClaimer reports a claimer that cannot record that a push made no commit.
var errWriteBackClaimer = errors.New("write-back: the claimer of the jobs cannot end a push that made no commit")

// newEditViewer returns the viewer of the edits of a job. The access limits of the
// unit hold for a view as for an approval. It returns false on a server with no
// Git host service or no gate service, which starts no write-back.
func newEditViewer(svc services, cfg *settings) (*writebacksvc.Viewer, bool, error) {
	if svc.forgeSvc == nil || svc.gates == nil || cfg.authorizer == nil {
		return nil, false, nil
	}

	log, ok := cfg.namespaceStore.(job.DenialAuditor)
	if !ok {
		return nil, false, errWriteBackPorts
	}

	viewer, err := writebacksvc.NewViewer(writebacksvc.ViewerConfig{
		Authorizer: newUnitLimits(cfg, svc.gates),
		Audit:      log, Now: cfg.now,
		OpenHost: func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (writebacksvc.Reader, error) {
			return svc.forgeSvc.Open(ctx, e, ns, id)
		},
	})
	if err != nil {
		return nil, false, fmt.Errorf("edit viewer: %w", err)
	}

	return viewer, true, nil
}
