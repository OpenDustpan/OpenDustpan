package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/removalalertsvc"
	"opendustpan.org/opendustpan/internal/store/groupclaims"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/localuser/argon2id"
	"opendustpan.org/opendustpan/pkg/localuser/blocklist"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// serverExtras holds the parts of the installation API that newServerHandler
// builds after the principals: the audit store of the installation, the
// settings service, the local user service and the passkey service. passkeys
// is nil when the server keeps no passkeys.
type serverExtras struct {
	audit      audit.ServerStore
	settings   *setting.Service
	localUsers *localusersvc.Service
	passkeys   *mfasvc.Service
}

// newServerExtras builds the serverExtras of cfg.
func newServerExtras(cfg *settings, deps installationDeps, principals *principal.Service) (serverExtras, error) {
	none := serverExtras{audit: nil, settings: nil, localUsers: nil, passkeys: nil}

	serverAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return none, err
	}

	settingsSvc := newSettingService(cfg, cfg.namespaceStore)

	// With no settings, nobody can turn built-in MFA on. A nil service never
	// goes into the interface.
	var mfaPolicy mfa.PolicySource
	if settingsSvc != nil {
		mfaPolicy = mfasvc.NewSettingsPolicy(settingsSvc)
	}

	if setErr := wireBreakGlassLimit(cfg, deps, settingsSvc, serverAudit); setErr != nil {
		return none, setErr
	}

	if wireErr := wireBreakGlassRequests(cfg, deps, serverAudit); wireErr != nil {
		return none, wireErr
	}

	localUsers, err := newLocalUserService(cfg, principals, settingsSvc, mfaPolicy, deps.signIn)
	if err != nil {
		return none, err
	}

	// A rotation hands the caller the account. Without the access service, or
	// without grants in the store, no stored grant can show the reach of the
	// caller, so the rotation reads no reach and fails closed.
	var reach *access.ReachConfig

	if deps.services.access != nil {
		reachCfg, reachErr := reachConfig(cfg)
		if reachErr != nil {
			return none, reachErr
		}

		reach = &reachCfg
	}

	checks := passkeyAccess{
		entries: serverAudit, authz: cfg.authorizer, reach: reach,
		window: func(ctx context.Context) time.Duration {
			return freshnessWindowOf(ctx, deps.policies, cfg.logger)
		},
	}

	passkeys, err := newPasskeyService(cfg.namespaceStore, cfg.publicURL, cfg.now, cfg.logger, checks)
	if err != nil {
		return none, err
	}

	wireErr := wireSecondFactor(cfg, deps, secondFactorParts{
		principals: principals, settingsSvc: settingsSvc, serverAudit: serverAudit,
		localUsers: localUsers, passkeys: passkeys.service, mfaPolicy: mfaPolicy, checks: checks,
	})
	if wireErr != nil {
		return none, wireErr
	}

	return serverExtras{
		audit: serverAudit, settings: settingsSvc, localUsers: localUsers.service,
		passkeys: passkeys.service,
	}, nil
}

// secondFactorParts holds the parts that wire the second factors of the sign-in.
type secondFactorParts struct {
	principals  *principal.Service
	settingsSvc *setting.Service
	serverAudit audit.ServerStore
	localUsers  localUserWiring
	passkeys    *mfasvc.Service
	mfaPolicy   mfa.PolicySource
	checks      passkeyAccess
}

// wireSecondFactor wires the factor gate, the enrollment codes, the TOTP
// enrollment and the sign-in. It does nothing without the sign-in.
func wireSecondFactor(cfg *settings, deps installationDeps, in secondFactorParts) error {
	if deps.signIn == nil {
		return nil
	}

	gate, gateErr := newSecondFactorGate(cfg, deps, in.mfaPolicy, in.serverAudit, in.passkeys)
	if gateErr != nil {
		return gateErr
	}

	if codesErr := wireEnrollmentCodes(cfg, deps.signIn, in.settingsSvc, in.checks); codesErr != nil {
		return codesErr
	}

	if totpErr := wireTOTPEnrollment(cfg, deps.signIn, gate, in.serverAudit, in.passkeys); totpErr != nil {
		return totpErr
	}

	return wireSignIn(cfg, deps, signInWiring{
		principals: in.principals, settings: in.settingsSvc, audit: in.serverAudit, gate: gate,
		localUsers: in.localUsers,
	})
}

// wireBreakGlassLimit gives the sessions of the sign-in the reader of the
// break-glass session limit and the recorder of a failed read. Without the
// sign-in or the settings service it sets nothing, and the default applies.
func wireBreakGlassLimit(
	cfg *settings, deps installationDeps, settingsSvc *setting.Service, serverAudit audit.ServerStore,
) error {
	if deps.signIn == nil || settingsSvc == nil {
		return nil
	}

	var onAuditFailure func()
	if deps.observed != nil {
		onAuditFailure = deps.observed.IncAuditAppendFailure
	}

	failed := breakGlassLimitFailedOf(serverAudit, cfg.breakGlassLimitLimiter, cfg.logger, cfg.now, onAuditFailure)

	if err := deps.signIn.Sessions.SetBreakGlassLimit(breakGlassLimitOf(settingsSvc), failed); err != nil {
		return fmt.Errorf("break-glass session limit: %w", err)
	}

	return nil
}

// signInWiring holds the services that wireSignIn joins.
type signInWiring struct {
	principals *principal.Service
	settings   *setting.Service
	audit      audit.ServerStore
	gate       secondFactorWiring
	localUsers localUserWiring
}

// wireSignIn builds the removal alert service and the sign-in service over
// the store of cfg.
func wireSignIn(cfg *settings, deps installationDeps, in signInWiring) error {
	gate := in.gate

	wiring, err := removalAlertServiceOf(cfg, in.settings, in.audit)
	if err != nil {
		return err
	}

	var nextToSSO func(ctx context.Context) (bool, error)
	if in.localUsers.service != nil {
		nextToSSO = in.localUsers.service.NextToSSO
	}

	// A nil gate never goes into the interface: the handler would mount the
	// second-factor route on a gate that is not there.
	if gate.gate != nil {
		deps.signIn.SecondFactor = gate.gate
	}

	deps.signIn.MFA = gate.policy

	stored, ok := cfg.namespaceStore.(session.ProviderSessionStore)
	if !ok {
		stored = nil
	}

	deps.signIn.Service, err = newSignInService(signInServiceInputs{
		principals: in.principals, store: cfg.namespaceStore, sessions: deps.signIn.Sessions, audit: in.audit,
		logger: cfg.logger, onAuditFailure: deps.observed.IncAuditAppendFailure, removals: wiring.service,
		protected: protectedGroupsOf(deps.services.access), cover: coverCheckOf(deps.services.access),
		secondFactor: gate.password, nextToSSO: nextToSSO,
		bindings: signInBindings{now: cfg.now, stored: stored, binding: staticBinding(cfg)},
	})
	if err != nil {
		return err
	}

	// The settings service exists only now. Before this line, a stored directory
	// with a plain URL is refused.
	if dirs, ok := deps.signIn.Directories.(*directories); ok {
		dirs.settings = in.settings
	}
	deps.signIn.PasswordProviders, err = passwordProviders(cfg, in.settings)

	return err
}

// removalAlertWiring holds the service of the removal alert. The service is
// nil when the store keeps no removals, no member count or no notifications:
// the sign-in service then records no removal.
type removalAlertWiring struct {
	service *removalalertsvc.Service
}

// removalAlertServiceOf builds the removal alert service of the store of
// cfg. The limits reader is nil when the server keeps no settings: the
// service then applies the default limits.
func removalAlertServiceOf(
	cfg *settings, settingsSvc *setting.Service, serverAudit audit.ServerStore,
) (removalAlertWiring, error) {
	none := removalAlertWiring{service: nil}

	log, logOK := cfg.namespaceStore.(principal.RemovalLog)
	members, membersOK := cfg.namespaceStore.(removalalertsvc.MemberCounter)
	outbox, outboxOK := cfg.sinks.store.(notify.Outbox)

	if !logOK || !membersOK || !outboxOK {
		// The removal alert is off for a store that cannot keep its records.
		// The warning line is the record of that choice: a store of the SDK
		// may leave these ports out, and the built-in stores implement them.
		cfg.logger.Warn("removal alert: off, the store does not keep its records",
			slog.Bool("removal_log", logOK), slog.Bool("member_count", membersOK),
			slog.Bool("notification_outbox", outboxOK))

		return none, nil
	}

	svc, err := removalalertsvc.New(removalalertsvc.Config{
		Log: log, Members: members, Outbox: outbox, Audit: serverAudit,
		Logger: cfg.logger, Now: cfg.now, Limits: removalAlertLimitsOf(settingsSvc),
	})
	if err != nil {
		return none, fmt.Errorf("removal alert service: %w", err)
	}

	return removalAlertWiring{service: svc}, nil
}

// breakGlassLimitReason is the reason of the audit entry of a failed read of
// the limit of a break-glass session. It is fixed text: the error of the read
// goes to the log line only, because it can hold text of the store.
const breakGlassLimitReason = "the break-glass session limit could not be read; " +
	"break-glass sessions are refused until it can be read"

// breakGlassLimitKey is the key of the failed reads of the limit of a
// break-glass session in their limiter. A failed read is a fault of the
// installation, not of one caller, so all failed reads share one key.
func breakGlassLimitKey() denylimit.Key {
	return denylimit.Key{
		Principal: history.ServerSubject, Action: session.ActionBreakGlassLimitUnread,
		Kind: "setting:" + session.SettingBreakGlassMaxLength, Scope: audit.ServerScope,
	}
}

// breakGlassLimitAudit writes the audit entries of the failed reads of the
// limit of a break-glass session through a denial limiter: each request of a
// break-glass session reads the limit again, so a caller can repeat the
// refusal. The first failed read of a window writes the entry. The limiter
// counts each later failed read of the window, and the next entry carries the
// count, so no failed read leaves the count.
type breakGlassLimitAudit struct {
	entries        audit.ServerStore
	limiter        *denylimit.Limiter
	logger         *slog.Logger
	now            func() time.Time
	onAuditFailure func()
}

// breakGlassLimitFailedOf returns the recorder of a failed read of the limit
// of a break-glass session: one ERROR log line with the error for each failed
// read, and an audit entry of the kind security with the outcome failure in
// the scope of the installation, within the bound of limiter. A failed append
// writes a second ERROR line, counts in onAuditFailure and gives the write
// back to the limiter: the refusal of the session does not wait for the
// record.
func breakGlassLimitFailedOf(
	entries audit.ServerStore, limiter *denylimit.Limiter, logger *slog.Logger, now func() time.Time,
	onAuditFailure func(),
) func(ctx context.Context, err error) {
	a := breakGlassLimitAudit{
		entries: entries, limiter: limiter, logger: logger, now: now, onAuditFailure: onAuditFailure,
	}

	return a.record
}

// record writes the records of one failed read.
func (a breakGlassLimitAudit) record(ctx context.Context, err error) {
	a.logger.ErrorContext(ctx, "break-glass session limit: read failed, the session is refused",
		slog.String("setting", session.SettingBreakGlassMaxLength), slog.String("error", err.Error()))

	// The record must survive a canceled request: it explains a refusal.
	ctx = context.WithoutCancel(ctx)
	key := breakGlassLimitKey()
	decision := a.limiter.Allow(key)

	a.writePendings(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	entry := breakGlassLimitEntry(a.now().UTC(), audit.ChannelFrom(ctx), decision.Suppressed)
	if !a.append(ctx, entry) {
		a.limiter.Release(key, decision)
	}
}

// flush writes the counts that the limiter still holds. The server calls it
// once at shutdown.
func (a breakGlassLimitAudit) flush(ctx context.Context) {
	a.writePendings(ctx, a.limiter.Drain())
}

// writePendings writes one entry for each count of pendings with the key of
// the failed reads. A count that fails to append goes back to the limiter.
//
// Defense in depth: the limiter holds only the key of the failed reads. This
// check stays so that a count of another key never gets the label of this
// entry; it does not rely on the limiter.
func (a breakGlassLimitAudit) writePendings(ctx context.Context, pendings []denylimit.Pending) {
	var failed []denylimit.Pending

	for i := range pendings {
		p := &pendings[i]
		if p.Overflow || p.Key != breakGlassLimitKey() || p.Suppressed <= 0 {
			continue
		}

		if !a.append(ctx, breakGlassLimitEntry(a.now().UTC(), audit.ChannelFrom(ctx), p.Suppressed)) {
			failed = append(failed, *p)
		}
	}

	if len(failed) > 0 {
		a.limiter.Hold(failed)
	}
}

// append writes e and reports whether the store kept it. A failed append
// writes an ERROR line and counts in onAuditFailure.
func (a breakGlassLimitAudit) append(ctx context.Context, e audit.Entry) bool {
	if _, err := a.entries.AppendServer(ctx, e); err != nil {
		a.logger.ErrorContext(ctx, "break-glass session limit: the audit entry of the failed read was not written",
			slog.String("error", err.Error()))

		if a.onAuditFailure != nil {
			a.onAuditFailure()
		}

		return false
	}

	return true
}

// breakGlassLimitEntry returns the audit entry of a failed read of the limit
// of a break-glass session at the time at. further is the count of the other
// failed reads that the entry stands for, which the limiter did not record
// one by one.
func breakGlassLimitEntry(at time.Time, channel audit.Channel, further int) audit.Entry {
	reason := breakGlassLimitReason
	if further > 0 {
		reason = fmt.Sprintf("%s; %d further failed reads in the last window were not recorded one by one",
			reason, further)
	}

	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: history.ServerSubject, IDPSubject: "", TokenID: "",
		Action: session.ActionBreakGlassLimitUnread, Object: "setting:" + session.SettingBreakGlassMaxLength,
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: channel, Kind: audit.KindSecurity, Outcome: audit.OutcomeFailure, RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: reason, Origin: nil,
	}
}

// breakGlassLimitOf returns the reader of the limit of a break-glass session
// from the settings service: the effective value of the setting, whatever
// layer holds it. A reader that fails makes the sessions refuse each
// break-glass session until the read works again.
func breakGlassLimitOf(settingsSvc *setting.Service) session.BreakGlassLimit {
	return func(ctx context.Context) (time.Duration, error) {
		item, err := settingsSvc.Effective(ctx, setting.InstallationScope(), session.SettingBreakGlassMaxLength)
		if err != nil {
			return 0, fmt.Errorf("read the break-glass session limit: %w", err)
		}

		return session.ParseBreakGlassMaxLength(item.Value)
	}
}

// breakGlassTestPeriodOf returns the reader of the break-glass test period
// from the settings service: the effective value of the setting, whatever
// layer holds it. A reader that fails makes the read of the period fail.
func breakGlassTestPeriodOf(settingsSvc *setting.Service) func(context.Context) (time.Duration, error) {
	return func(ctx context.Context) (time.Duration, error) {
		item, err := settingsSvc.Effective(ctx, setting.InstallationScope(), principal.SettingBreakGlassTestPeriod)
		if err != nil {
			return 0, fmt.Errorf("read the break-glass test period: %w", err)
		}

		return principal.ParseBreakGlassTestPeriod(item.Value)
	}
}

// removalAlertLimitsOf returns the reader of the removal alert limits from
// the settings service: the effective value of each setting, whatever layer
// holds it. A reader that fails makes the service store no removal and write
// the record of the failed read. A nil settings service gives a nil reader,
// and the defaults apply: then no setting exists to read.
func removalAlertLimitsOf(settingsSvc *setting.Service) removalalertsvc.Limits {
	if settingsSvc == nil {
		return nil
	}

	return func(ctx context.Context) (principal.RemovalAlertLimits, error) {
		count, err := settingsSvc.Effective(ctx, setting.InstallationScope(), principal.SettingRemovalAlertCount)
		if err != nil {
			return principal.RemovalAlertLimits{}, fmt.Errorf("read the removal alert count: %w", err)
		}

		percent, err := settingsSvc.Effective(ctx, setting.InstallationScope(), principal.SettingRemovalAlertPercent)
		if err != nil {
			return principal.RemovalAlertLimits{}, fmt.Errorf("read the removal alert percent: %w", err)
		}

		window, err := settingsSvc.Effective(ctx, setting.InstallationScope(), principal.SettingRemovalAlertWindow)
		if err != nil {
			return principal.RemovalAlertLimits{}, fmt.Errorf("read the removal alert window: %w", err)
		}

		c, err := principal.ParseRemovalAlertCount(count.Value)
		if err != nil {
			return principal.RemovalAlertLimits{}, fmt.Errorf("parse the removal alert count: %w", err)
		}

		p, err := principal.ParseRemovalAlertPercent(percent.Value)
		if err != nil {
			return principal.RemovalAlertLimits{}, fmt.Errorf("parse the removal alert percent: %w", err)
		}

		w, err := principal.ParseRemovalAlertWindow(window.Value)
		if err != nil {
			return principal.RemovalAlertLimits{}, fmt.Errorf("parse the removal alert window: %w", err)
		}

		return principal.RemovalAlertLimits{Count: c, Percent: p, Window: w}, nil
	}
}

// localUserWiring holds the service of the local users. The service is nil
// when the store keeps no local users, no principals, no audit log or no
// lockout by name: then no local user route is mounted, so the password
// sign-in never runs without its lockout.
type localUserWiring struct {
	service *localusersvc.Service
}

// newLocalUserService builds the service of the local users. The settings
// service is nil when the server keeps no settings: the service then applies
// the default of each password setting.
func newLocalUserService(
	cfg *settings, principals *principal.Service, settingsSvc *setting.Service, mfaPolicy mfa.PolicySource,
	signIn *serverapi.SignIn,
) (localUserWiring, error) {
	none := localUserWiring{service: nil}

	store, ok := cfg.namespaceStore.(localusersvc.Stores)
	if !ok || principals == nil {
		return none, nil
	}

	entries, ok := cfg.namespaceStore.(localusersvc.Auditor)
	if !ok {
		return none, nil
	}

	locks, ok := cfg.namespaceStore.(authgate.NameLockCounter)
	if !ok {
		return none, nil
	}

	keys, ok := cfg.namespaceStore.(localusersvc.NameKeys)
	if !ok {
		return none, nil
	}

	// A store that cannot find a principal by its subject leaves Subjects
	// nil: the unlock and the read of the counts then refuse each caller
	// with an access token, which fails closed.
	var subjects localusersvc.Subjects
	if found, isSubjects := cfg.namespaceStore.(localusersvc.Subjects); isSubjects {
		subjects = found
	}

	budget, err := argon2id.NewBudget(cfg.passwordHashBudgetKiB)
	if err != nil {
		return none, fmt.Errorf("password hash budget: %w", err)
	}

	hasher, err := argon2id.New(budget)
	if err != nil {
		return none, fmt.Errorf("password hasher: %w", err)
	}

	var settingsPort localusersvc.Settings
	if settingsSvc != nil {
		settingsPort = settingsSvc
	}

	reach, err := reachConfig(cfg)
	if err != nil {
		return none, err
	}

	svc, err := localusersvc.New(localusersvc.Config{
		Store:      store,
		Principals: principals,
		// Without a console sign-in the server has no session origin: the
		// policy shows the cause.
		ConsoleSignIn: consoleSignInOf(cfg, signIn),
		Hasher:        hasher,
		Blocklist:     blocklist.Embedded(),
		Audit:         entries,
		Locks:         locks,
		Keys:          keys,
		Settings:      settingsPort,
		SSO:           identityProviders(cfg, signIn), MFA: mfaPolicy, Reach: reach, Subjects: subjects,
		Kind: cfg.installationKind,
		Now:  cfg.now,
		Log:  cfg.logger,
	})
	if err != nil {
		return none, fmt.Errorf("local users: %w", err)
	}

	return localUserWiring{service: svc}, nil
}

// reachConfig returns the reach config of the store. A store that keeps no
// grants gives an empty config: a reset of a person and a token change then
// fail closed.
func reachConfig(cfg *settings) (access.ReachConfig, error) {
	none := access.ReachConfig{
		Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Settings: nil,
		Now: nil,
	}

	stores, ok := cfg.namespaceStore.(accessStores)
	if !ok {
		return none, nil
	}

	collections, err := unitCollections(cfg)
	if err != nil {
		return none, err
	}

	reach := reachWithProfiles(access.ReachConfig{
		Grants: stores, Roles: stores, Callers: stores, Principals: stores, Collections: collections, Units: stores,
		Settings: nil,
		Now:      nil,
	}, cfg)

	// The service is set only when it is not nil, so that a nil service does not
	// become a non-nil port. A nil port makes the reach fail closed.
	if svc := newSettingService(cfg, cfg.namespaceStore); svc != nil {
		reach.Settings = svc
	}

	return reach, nil
}

// identityProviders returns the function that tells whether the installation
// has an identity provider: a provider of the configuration, or an enabled
// stored provider. A damaged provider counts: the installation still has it, and
// no one decided to go back to passwords, which would skip the second factor and
// the offboarding of the provider. A store that cannot list the providers returns
// its error, and the password sign-in then fails closed.
func identityProviders(cfg *settings, signIn *serverapi.SignIn) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		if len(cfg.oidcProviders) > 0 || len(cfg.ldapProviders) > 0 {
			return true, nil
		}

		if signIn == nil || signIn.Admin == nil {
			return false, nil
		}

		list, err := signIn.Admin.List(ctx)
		if err != nil {
			return false, fmt.Errorf("list the sign-in providers: %w", err)
		}

		// A provider whose settings the server cannot read counts here: a damaged row
		// must not turn on the password sign-in.
		for i := range list {
			if list[i].Enabled {
				return true, nil
			}
		}

		return false, nil
	}
}

// coverCheckOf returns the cover check of each add of a group claim sync: the
// check that a member add through the API runs in its transaction. With no
// access service it returns nil, and the applier refuses each add.
func coverCheckOf(grants *access.Service) groupclaims.CoverCheck {
	if grants == nil {
		return nil
	}

	return grants.GroupReachCheck
}

// consoleSignInOf returns the condition of the console sign-in of cfg for the
// local-user service. A sign-in that exists with a condition that is not on,
// or a condition that is on with no sign-in, gives the cause of a missing
// public URL: the password sign-in stays off.
func consoleSignInOf(cfg *settings, signIn *serverapi.SignIn) consolesignin.Condition {
	c := cfg.consoleSignIn

	// Defense in depth: newConsoleSignIn sets the condition from the same
	// checks that build signIn. This check stays so that a change to one of
	// them never turns the password sign-in on with no console sign-in.
	if signIn != nil && c.On() {
		return c
	}

	if signIn == nil && c.Off() {
		return c
	}

	return consolesignin.NoPublicURL
}
