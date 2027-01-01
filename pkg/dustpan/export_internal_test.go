package dustpan

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/registry/sweep"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// AllowMFALockout lets the settings take the values that can lock out a person
// with no factor, which a server refuses: mfa.requireForAll, and mfa.enabled
// with a password sign-in that is set to "true". The tests of the gate use it.
func AllowMFALockout() Option {
	return func(o *settings) { o.mfaLockoutAllowed = true }
}

// RouteSource is the list of the route patterns of one mounted adapter.
type RouteSource struct {
	Name     string
	Patterns []string
}

// Operations returns the joined operations of the adapters that the server
// mounts.
func (s *Server) Operations() []apidesc.Operation {
	if s.mounted == nil {
		return nil
	}

	return s.mounted.operations()
}

// RouteSources returns the route patterns of each mounted adapter.
func (s *Server) RouteSources() []RouteSource {
	if s.mounted == nil {
		return nil
	}

	sources := s.mounted.routeSources()
	out := make([]RouteSource, 0, len(sources))

	for _, source := range sources {
		out = append(out, RouteSource{Name: source.name, Patterns: source.patterns})
	}

	return out
}

// HandlerNames returns the names of the adapters that the server mounts.
func (s *Server) HandlerNames() []string {
	if s.mounted == nil {
		return nil
	}

	var out []string

	for _, h := range s.mounted.handlers() {
		out = append(out, h.name)
	}

	return out
}

// RootPatterns is what the root mux recorded.
type RootPatterns struct {
	// Direct holds the patterns that code registered directly.
	Direct []string
	// Mounted holds the paths that mountV1 added from the patterns of an
	// adapter.
	Mounted []string
}

// RootPatterns returns the patterns that the root mux recorded.
func (s *Server) RootPatterns() RootPatterns {
	if s.root == nil {
		return RootPatterns{Direct: nil, Mounted: nil}
	}

	return RootPatterns{
		Direct:  append([]string(nil), s.root.patterns...),
		Mounted: append([]string(nil), s.root.mounted...),
	}
}

// AllHandlerNames returns the names of every adapter slot, mounted or not.
func (s *Server) AllHandlerNames() []string {
	if s.mounted == nil {
		return nil
	}

	var out []string

	for _, h := range s.mounted.allHandlers() {
		out = append(out, h.name)
	}

	return out
}

// HandlerPackages returns the Go package of each adapter that the server
// mounts, by the name of the adapter.
func (s *Server) HandlerPackages() map[string]string {
	out := map[string]string{}

	if s.mounted == nil {
		return out
	}

	for _, h := range s.mounted.handlers() {
		t := reflect.TypeOf(h.handler)
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}

		out[h.name] = t.PkgPath()
	}

	return out
}

// ToolServices holds the domain services of the tools that newServices builds.
// The conformance suite of output sharing uses them to make units and states
// through the same code as a server.
type ToolServices struct {
	Namespaces *namespace.Service
	Stacks     *stack.Service
	Updates    *stack.Updates
	Workspaces *workspace.Service
}

// NewToolServices builds the domain services from opts as a server does, with
// an authorizer that only an administrator passes, and returns the services
// of the tools.
func NewToolServices(opts ...Option) (ToolServices, error) {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	cfg.authorizer = identity.AdminOnly{}

	svc, err := newServices(cfg, nil, cfg.authorizer)
	if err != nil {
		return ToolServices{}, err
	}

	return ToolServices{
		Namespaces: svc.namespaces, Stacks: svc.stacks, Updates: svc.updates, Workspaces: svc.workspaces,
	}, nil
}

// NewRegistryServiceForTest builds the registry service from opts as a server
// does, with no start check of NewServer before it, so that a test reaches the
// store checks of the registry wiring alone.
func NewRegistryServiceForTest(opts ...Option) error {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	_, err := newRegistryService(cfg, grantHolders{access: nil}, nil, func() {})

	return err
}

// NewRegistryServiceWithRingForTest is NewRegistryServiceForTest with the
// session key ring that signs the plugin download URLs. It returns the service.
func NewRegistryServiceWithRingForTest(ring *sessionkeysvc.Ring, opts ...Option) (*service.Service, error) {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	return newRegistryService(cfg, grantHolders{access: nil}, ring, func() {})
}

// NewRegistryProtocolForTest builds the settings of the registry protocol from
// opts as a server does, with the public URL publicURL and the session key ring
// ring. A nil ring is a server with no session key ring.
func NewRegistryProtocolForTest(publicURL string, ring *sessionkeysvc.Ring, opts ...Option) error {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	_, err := newRegistryProtocol(cfg, grantHolders{access: nil}, publicURL, ring, func() {})

	return err
}

// PlanJob runs the job planner of the server over the pools, as the job
// service does at a start.
func PlanJob(
	ctx context.Context, pools runner.PoolStore, unit identity.Object, req *job.StartRequest,
) (job.Spec, error) {
	return jobPlanner{pools: pools, connections: nil}.Plan(ctx, unit, req)
}

// ManualLockPhaseStart builds the manual lock service from opts as a server
// does, with an authorizer that only an administrator passes, and returns when
// the phase of job jobID on unit started. It returns the zero time when the
// service has no phase clock or the clock has no answer.
func ManualLockPhaseStart(
	ctx context.Context, unit manuallock.Unit, jobID string, opts ...Option,
) (time.Time, error) {
	cfg := defaultSettings()
	for _, opt := range opts {
		opt(cfg)
	}

	cfg.authorizer = identity.AdminOnly{}

	svc, err := newManualLockService(cfg.namespaceStore, cfg.jobStore, cfg.now, cfg.authorizer)
	if err != nil {
		return time.Time{}, err
	}

	if svc == nil {
		return time.Time{}, errNoManualLockService
	}

	return svc.PhaseStart(ctx, unit, jobID), nil
}

var errNoManualLockService = errors.New("no manual lock service")

// ManualLocks returns the manual lock service that the server wired, or nil.
// A test calls it to reach the service layer with no route in front.
func (s *Server) ManualLocks() *manuallock.Service {
	return s.manualLocks
}

// ArtifactSweeper returns the artifact sweeper that the server wired, or nil.
// A test calls it to drive the sweep of a started server.
func (s *Server) ArtifactSweeper() *job.ArtifactSweeper {
	return s.artifactSweeper
}

var errNoRegistrySweep = errors.New("the server has no schedule and no kind of the registry sweep")

// RunRegistrySweep runs the step of the registry sweep under claim, as the
// runner does. It fails when the server does not schedule the sweep each hour.
func (s *Server) RunRegistrySweep(ctx context.Context, claim durable.Claim) ([]byte, error) {
	scheduled := slices.ContainsFunc(s.jobSchedules(), func(d durable.ScheduleSpec) bool {
		return d.Name == sweep.Name && d.Kind == sweep.Kind && d.Interval == time.Hour
	})

	for _, k := range s.jobKinds() {
		if scheduled && k.Kind == sweep.Kind && len(k.Steps) == 1 {
			var op durable.Operation

			op.Claim = claim

			return k.Steps[0].Run(ctx, durable.StepContext{Operation: op, Fence: claim.Step(k.Steps[0].Name)})
		}
	}

	return nil, errNoRegistrySweep
}

// UngatedHandler returns the root handler before the start gate and the
// component gate, so that a test can send a request to a server that did not
// start.
func (s *Server) UngatedHandler() http.Handler {
	return s.ungated
}

// DescribeOperations returns the operations of the mounted adapters after the
// checks that the assembly runs, or the error that stops a server.
func (s *Server) DescribeOperations() ([]apidesc.Operation, error) {
	if s.mounted == nil {
		return nil, nil
	}

	return s.mounted.describeOperations()
}

// WrappedRoute returns a copy of s with the adapter name wrapped so that it
// serves pattern too. The wrapper lists pattern among the patterns of the
// adapter, and op among its operations when op is not nil. A server that does
// not mount name, or whose adapter lists no routes, is returned unchanged.
func (s *Server) WrappedRoute(name, pattern string, op *apidesc.Operation) *Server {
	if s.mounted == nil {
		return s
	}

	mount := *s.mounted

	for _, h := range mount.allHandlers() {
		if h.name != name {
			continue
		}

		wrapped, ok := newExtraRoute(h.handler, pattern, op)
		if !ok {
			return s
		}

		mount, ok = withAdapterHandler(&mount, name, wrapped)
		if !ok {
			return s
		}

		copied := *s
		copied.mounted = &mount

		return &copied
	}

	return s
}

// extraRoute is one mounted adapter with one more route.
type extraRoute struct {
	http.Handler

	patterns []string
	ops      []apidesc.Operation
}

// RegisteredPatterns returns the patterns of the adapter and the extra route.
func (h extraRoute) RegisteredPatterns() []string { return h.patterns }

// Operations returns the operations of the adapter and the extra route.
func (h extraRoute) Operations() []apidesc.Operation { return h.ops }

// newExtraRoute wraps base with one more route. It returns false when base
// does not list both its patterns and its operations.
func newExtraRoute(base http.Handler, pattern string, op *apidesc.Operation) (extraRoute, bool) {
	patterns, ok := base.(patternLister)
	if !ok {
		var none extraRoute

		return none, false
	}

	operations, ok := base.(operationLister)
	if !ok {
		var none extraRoute

		return none, false
	}

	mux := http.NewServeMux()
	mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.Handle("/", base)

	ops := append([]apidesc.Operation(nil), operations.Operations()...)
	if op != nil {
		ops = append(ops, *op)
	}

	return extraRoute{
		Handler:  mux,
		patterns: append(append([]string(nil), patterns.RegisteredPatterns()...), pattern),
		ops:      ops,
	}, true
}

// withAdapterHandler returns a copy of original with the handler of the adapter
// called name replaced.
func withAdapterHandler(original *adapters, name string, h http.Handler) (adapters, bool) {
	a := *original
	set := adapterHandlerSetter(&a, name)
	if set == nil {
		return a, false
	}

	set(h)

	return a, true
}

// adapterHandlerSetter returns a function that sets the handler field of a
// that has the name, or nil.
func adapterHandlerSetter(a *adapters, name string) func(http.Handler) {
	fields := map[string]func(http.Handler){
		"server":    func(h http.Handler) { a.server = h },
		"inventory": func(h http.Handler) { a.inventory = h },
		"audit":     func(h http.Handler) { a.audit = h },
		"context":   func(h http.Handler) { a.context = h },
		"decisionrecords": func(h http.Handler) {
			a.decisionRecords = h
		},
		"runners":        func(h http.Handler) { a.runners = h },
		"runnerpools":    func(h http.Handler) { a.runnerPools = h },
		"profiles":       func(h http.Handler) { a.profiles = h },
		"issuer":         func(h http.Handler) { a.issuer = h },
		"githostwebhook": func(h http.Handler) { a.gitHostWebhook = h },
		"sinks":          func(h http.Handler) { a.sinks = h },
		"jobs":           func(h http.Handler) { a.jobs = h },
		"triggers":       func(h http.Handler) { a.triggers = h },
		"unitsettings":   func(h http.Handler) { a.unitSettings = h },
		"drift":          func(h http.Handler) { a.drift = h },
		"changeorders":   func(h http.Handler) { a.changeOrders = h },
		"registry":       func(h http.Handler) { a.registry = h },
		"sourcefilter":   func(h http.Handler) { a.sourceFilter = h },
		"trustrules":     func(h http.Handler) { a.trustRules = h },
		"selfservice":    func(h http.Handler) { a.selfService = h },
		"state":          func(h http.Handler) { a.state = h },
		"pulumi":         func(h http.Handler) { a.pulumi = h },
		"tfe":            func(h http.Handler) { a.tfe = h },
		"tofuhttp":       func(h http.Handler) { a.tofuHTTP = h },
	}

	return fields[name]
}

// ErrStoreDatabaseForm is the refusal of a database value that names no
// built-in store.
var ErrStoreDatabaseForm = errStoreDatabaseForm

// OpenPostgresStoreForTest runs openPostgresStore, so that a test reaches the
// form check of the inner layer.
func OpenPostgresStoreForTest(ctx context.Context, dsn string) (*BuiltinStore, error) {
	return openPostgresStore(ctx, dsn, defaultStoreConfig())
}

// OpenBuiltinPostgresForTest runs openBuiltinPostgres with a default settings
// value and a built-in store whose dsn is the given value, so that a test
// reaches the form check of the outer layer.
func OpenBuiltinPostgresForTest(dsn string) error {
	cfg := defaultSettings()

	builtin := newBuiltinStoreSettings(builtinStorePostgresDSN, nil)
	builtin.dsn = dsn

	return openBuiltinPostgres(cfg, &builtin)
}

// WithEveryJobTokenRoute opens every route to a job token. Only the tests have
// this option: they show that the guards behind the list of routes stop a request
// alone.
func WithEveryJobTokenRoute() Option {
	return func(cfg *settings) {
		cfg.jobTokenRoutes, cfg.jobTokenGateRoutes = []string{"/"}, []string{"/"}
	}
}

// WithOpenJobRouteGate opens the gate in front of the handlers and keeps the rule of
// the routes, so that a test shows that the rule stops a request alone.
func WithOpenJobRouteGate() Option {
	return func(cfg *settings) { cfg.jobTokenGateRoutes = []string{"/"} }
}

// JobRouteCode returns the code of a route in the key of the limiter.
func JobRouteCode(name string) string { return routeCode(name) }

// ListedJobTokenRoutes returns the patterns of the routes that a job token may call.
func ListedJobTokenRoutes() []string { return jobTokenRoutes() }

// JobTokenRouteListed reports whether the list of the routes of a job token has
// the route of r.
func JobTokenRouteListed(r *http.Request) bool { return newJobRouteList(jobTokenRoutes()).holds(r) }

// FlushDenials writes the audit entries that wait in memory, as the end of Run
// does, so that a black-box test can read them without a wait.
func (s *Server) FlushDenials(ctx context.Context) { s.flushDenials(ctx) }

// WithDenialClock gives the limit on repeated denials the clock now. A test with a
// clock that stands still gets no entry with the count of an ended window, however
// slow the machine is.
func WithDenialClock(now func() time.Time) Option {
	return func(c *settings) {
		c.denialLimiter = denylimit.New(denylimit.Config{
			Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: now,
		})
	}
}
