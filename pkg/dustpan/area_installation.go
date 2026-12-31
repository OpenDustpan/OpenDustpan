package dustpan

import (
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/agentsvc"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/jobproxysvc"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/storecheck"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/preferences"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// serverHandlerInputs holds the values that newServerHandler reads. The
// assembly fills each field; the installation area reads no other value.
type serverHandlerInputs struct {
	authenticator identity.Authenticator
	authorizer    identity.Authorizer
	// addressGate checks the client address against the IP allowlist of the
	// namespace in the path, with no policy.
	addressGate adapterAddressGate
	// store is the namespace store. The schema, journal, temporary
	// administrator and preferences ports come from it when it keeps them.
	lockStatic ipAllowlistLockStatic
	store      namespace.Store
	namespaces *namespace.Service
	access     *access.Service
	// reach reads the reach of a group for the protected flag of the group
	// routes.
	reach      access.ReachConfig
	tokens     *accesstoken.Service
	deleted    *deletedSweeper
	stateWrite stategate.Effective
	// cursors seals the cursor of each page of the namespace list.
	cursors secret.Wrapper
	// fresh decides whether a change asks for a fresh authentication.
	fresh freshstep.Policy

	// backups is the backup service and restores the restore service, both
	// nil when no backup target is configured. checks is the store check
	// service, or nil.
	backups     *backup.Service
	restores    *backup.RestoreService
	checks      *storecheck.Service
	maintenance *maintenance.Service
	observed    *metrics.ServerMetrics
	chain       *auditChain
	// policies is the session policy service, nil for a store with no
	// session policy. signIn is the console sign-in, nil with no provider.
	policies *session.Policies
	signIn   *serverapi.SignIn
	// consoleSignIn is the condition that decides whether signIn is set.
	consoleSignIn consolesignin.Condition
	// sessionKeys is the session key ring, or nil.
	sessionKeys *sessionkeysvc.Ring

	// The parts that the assembly builds after the principals.
	principals   *principal.Service
	gates        *gate.ConfigService
	proxyRules   *jobproxysvc.Service
	agent        *agentsvc.Service
	forgeService *forge.Service
	idempotency  *idempotent.Middleware
	extras       serverExtras

	// proxies are the trusted proxy settings, which the settings API shows.
	proxies proxySettings

	// shipper ships the audit entries to the audit sinks, or is nil.
	shipper          *audit.Shipper
	workers          *workerWatch
	instances        installation.InstanceStore
	agreement        *serverapi.Agreement
	installationKind installation.Kind
	denialLimiter    *denylimit.Limiter
	version          string
	logger           *slog.Logger
	now              func() time.Time
}

// newServerHandler builds the tool-neutral installation API. It carries the
// namespace service that creates namespaces, the backup service when a
// backup target is configured, else nil, the restore service when a backup
// target is configured, else nil, the maintenance service, the registry
// that the metrics route writes, the server version, the schema store that
// the upgrade check reads, and the principal service when the store keeps
// principals.
func newServerHandler(in *serverHandlerInputs) (*serverapi.Handler, error) {
	warnNoBreakGlassNotice(in.logger, in.principals)
	return buildServerHandler(in)
}

// warnNoBreakGlassNotice writes one Warn line when the principal store cannot
// write the break-glass disable notice in the transaction of the disable.
// Each disable of a break-glass account is then refused.
func warnNoBreakGlassNotice(logger *slog.Logger, principals *principal.Service) {
	if principals != nil && !principals.WritesBreakGlassNotice() && logger != nil {
		logger.Warn("break-glass notice: the principal store cannot write the notice " +
			"in the transaction of the change, so each disable and each delete of a break-glass account is refused")
	}
}

func buildServerHandler(in *serverHandlerInputs) (*serverapi.Handler, error) {
	firstAdminSvc, firstAdminMounted, err := newFirstAdministrator(in)
	if err != nil {
		return nil, err
	}

	// A nil *Service in the interface would not be a nil interface, so the
	// interface is set only when the routes are mounted.
	var firstAdmin serverapi.FirstAdministratorService
	if firstAdminMounted {
		firstAdmin = firstAdminSvc
	}

	handler, err := serverapi.NewHandler(withRecorders(withUnitLocks(&serverapi.Config{
		AddressGate:        in.addressGate,
		GitHost:            in.forgeService,
		Idempotency:        in.idempotency,
		Authenticator:      in.authenticator,
		Authorizer:         in.authorizer,
		Logger:             in.logger,
		Namespaces:         in.namespaces,
		Backups:            in.backups,
		Restores:           in.restores,
		Maintenance:        in.maintenance,
		Metrics:            in.observed,
		Version:            in.version,
		Schema:             schemaReporterOf(in.store),
		Journal:            journalReporterOf(in.store),
		Principals:         in.principals,
		Access:             in.access,
		Reach:              in.reach,
		Tokens:             in.tokens,
		Gates:              gatesPort(in.gates),
		UnitLocks:          nil,
		SessionPolicy:      in.policies,
		SessionKeys:        in.sessionKeys,
		Audit:              in.extras.audit,
		CheckpointEpochs:   checkpointEpochsOf(in.chain),
		OnAuditFailure:     in.observed.IncAuditAppendFailure,
		DenialLimiter:      in.denialLimiter,
		DeletedUnits:       in.deleted,
		TempAdmins:         tempReaderOf(in.store),
		Now:                in.now,
		AuditChain:         auditChainPort(in.chain),
		AuditSinks:         auditSinksOf(in.shipper),
		Workers:            in.workers,
		SignIn:             withPasskeys(in.signIn, in.extras.passkeys),
		ConsoleSignIn:      in.consoleSignIn,
		Preferences:        newPreferencesService(in.store, in.now),
		GitHostLinks:       newForgeLinkService(in.store, in.now),
		LocalUsers:         in.extras.localUsers,
		FirstAdministrator: firstAdmin,
		Settings:           in.extras.settings,
		InstallationKind:   in.installationKind,
		StateWriteGates:    in.stateWrite,
		Instances:          in.instances,
		Agreement:          in.agreement,
		StoreChecks:        in.checks,
		Cursors:            in.cursors,
		ProxyRules:         in.proxyRules,
		Agent:              in.agent,
		LockRecorder:       nil,
		NamespaceRecorder:  nil,
	}, in.store), in))
	if err != nil {
		return nil, fmt.Errorf("server api: %w", err)
	}

	return completeServerHandler(handler, in)
}

// completeServerHandler gives handler the parts that it takes after its
// construction.
func completeServerHandler(handler *serverapi.Handler, in *serverHandlerInputs) (*serverapi.Handler, error) {
	// The handler asks the same policy as the services and the store.
	handler.SetFreshPolicy(in.fresh)

	protection, err := signInProtection(in.proxies, in.extras.passkeys)
	if err != nil {
		return nil, err
	}

	handler.SetSignInProtection(protection)

	return handler, nil
}

// signInProtection returns what the settings API shows about the limits for
// callers who have not signed in. passkeys is nil when the server keeps no
// passkeys.
func signInProtection(proxies proxySettings, passkeys *mfasvc.Service) (*serverapi.SignInProtection, error) {
	resolver, err := newClientIPResolver(proxies)
	if err != nil {
		return nil, err
	}

	out := &serverapi.SignInProtection{
		LastUntrustedForwarder: nil, TrustedProxyHeader: string(resolver.Header()), TrustedProxies: resolver.Trusted(),
		Passkey: nil,
	}
	if proxies.untrusted != nil {
		out.LastUntrustedForwarder = proxies.untrusted.Last
	}

	if passkeys != nil {
		out.Passkey = &serverapi.PasskeyLimits{
			StartRefill: passkeyBeginRefill, StartDelay: passkeyBeginDelay, FailureWindow: passkeyFailureWindow,
			CheckWait: mfasvc.LaneWait, Starts: passkeyBeginBurst, Failures: passkeyFailureLimit,
			CommonPlaces: passkeys.Lanes().CommonPlaces(), BreakGlassPlaces: mfasvc.BreakGlassPlaces,
			LookupsPerAddress: mfasvc.LookupsPerAddress, Lookups: mfasvc.Lookups,
			WaitingPerAddress: mfasvc.WaitingPerAddress, Waiting: mfasvc.Waiting, BreakGlassReload: mfasvc.GlassReload,
			UsedChallenges: signinchallenge.MaxUsed,
		}
	}

	return out, nil
}

// withPasskeys returns a copy of the console sign-in signIn that holds the
// passkey service passkeys, or signIn as it is when the server has no console
// sign-in or no passkey service. The copy keeps the shared sign-in unchanged.
// A nil *mfasvc.Service never goes into the interface: the handler would
// mount the passkey routes on a service that is not there.
func withPasskeys(signIn *serverapi.SignIn, passkeys *mfasvc.Service) *serverapi.SignIn {
	if signIn == nil || passkeys == nil {
		return signIn
	}

	withService := *signIn
	withService.Passkeys = passkeys
	withService.PasskeySignIn = passkeys

	return &withService
}

// auditSinksOf returns the source of the audit sink list, or nil when no audit
// shipper is set.
//
//nolint:ireturn // The route reads the list through its own port.
func auditSinksOf(shipper *audit.Shipper) serverapi.AuditSinkSource {
	if shipper == nil {
		return nil
	}

	return shipper
}

// newPreferencesService builds the preferences service from the namespace
// store, or returns nil when the store keeps no preferences or no principals.
// Both SQL adapters keep both. A nil service makes the routes answer 501.
func newPreferencesService(st namespace.Store, now func() time.Time) *preferences.Service {
	store, ok := st.(preferences.Store)
	if !ok {
		return nil
	}

	people, ok := st.(preferences.People)
	if !ok {
		return nil
	}

	return preferences.NewService(store, people, now)
}

// schemaReporterOf returns the schema reporter of the namespace store, or
// nil when the store does not report applied migrations. Both SQL adapters
// report them.
//
// caller keeps the interface the installation API consumes.
//
//nolint:ireturn // The two SQL adapters share no concrete store type, so the
func schemaReporterOf(store namespace.Store) serverapi.SchemaReporter {
	reporter, ok := store.(serverapi.SchemaReporter)
	if !ok {
		return nil
	}

	return reporter
}

// withUnitLocks gives cfg the namespace store as the reader of the units and
// their held tool locks, when the store keeps the inventory. Both SQL adapters
// keep it. Without it, the save of a gate at state.write answers 503.
// withRecorders sets the lock recorder and the namespace recorder of cfg from
// the store of in, and returns cfg. Each one stays nil when the store cannot
// record it.
func withRecorders(cfg *serverapi.Config, in *serverHandlerInputs) *serverapi.Config {
	if _, ok := in.store.(audit.ConditionalAppender); ok && in.extras.settings != nil {
		cfg.LockRecorder = in.lockStatic
	}

	if recorder, ok := in.store.(audit.NamespaceRecorder); ok {
		cfg.NamespaceRecorder = recorder
	}

	return cfg
}

func withUnitLocks(cfg *serverapi.Config, store namespace.Store) *serverapi.Config {
	if reader, ok := store.(serverapi.UnitLocks); ok {
		cfg.UnitLocks = reader
	}

	return cfg
}

// journalReporterOf returns the journal reporter of the namespace store, or
// nil when the store does not count running journaled updates. Both SQL
// adapters count them.
//
//nolint:ireturn // The two SQL adapters share no concrete store type, so the
func journalReporterOf(store namespace.Store) serverapi.JournalReporter {
	reporter, ok := store.(serverapi.JournalReporter)
	if !ok {
		return nil
	}

	return reporter
}

// IPAllowlistLock reports whether the switch is on and whether it is locked.
// It exposes neither the list nor a stored value.
func (l ipAllowlistLockStatic) IPAllowlistLock() serverapi.IPAllowlistLock {
	value, locked := l.Lookup(ipallow.SettingEnabled)

	return serverapi.IPAllowlistLock{On: value.Value == envTrue, Locked: locked}
}

// LockEntry uses the same static layer as the installation settings.
func (l ipAllowlistLockStatic) LockEntry(name namespace.Name) (audit.Conditional, bool) {
	lock := l.IPAllowlistLock()
	if !lock.Locked {
		var none audit.Conditional
		return none, false
	}
	rec := ipallow.LockEntry(lock.On, name)
	rec.Entry.Channel = audit.ChannelAPI
	return rec, true
}
