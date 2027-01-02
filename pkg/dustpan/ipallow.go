package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/allowlistswitch"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// allowlistAuditTimeout bounds the write of a denial entry. The write
// outlives the request, so a canceled request never loses its entry.
const allowlistAuditTimeout = 5 * time.Second

// allowScope is the scope of an allowlist that refused a request.
type allowScope string

// The scopes of an allowlist.
const (
	allowScopeInstallation allowScope = "installation"
	allowScopeToken        allowScope = "token"
	allowScopeNamespace    allowScope = "namespace"
)

// allowDenial is one refusal: the scope that refused and the recorded client
// address.
type allowDenial struct {
	TokenID string
	Scope   allowScope
	Address netip.Addr
}

// allowDecision is the answer of the checker: denied, with the scope that
// refused.
type allowDecision struct {
	Scope  allowScope
	Denied bool
	// Unavailable says that the list could not be read because the database
	// does not answer. The request is denied, but no address was refused, so
	// the caller answers 503 and writes no denial entry.
	Unavailable bool
}

// allowChecker holds the installation list of one request. The namespace
// list is checked later, by ipallow.Gate, because the object is known only
// after the authentication. The checker fails closed on an unknown address.
type allowChecker struct {
	enabled      bool
	installation ipallow.List
	record       func(context.Context, allowDenial)
	// unavailable is true when the read of the list failed because the
	// database does not answer.
	unavailable bool
	// switchRead is true when the checker read the switch without an error, so
	// that the gate of the object checks of the same request can use the
	// value. A failed read leaves it false: the gate then reads the switch
	// itself, and an unreadable switch denies.
	switchRead bool
}

// newAllowChecker returns a checker for the lists. record writes the denial
// entry; nil records nothing.
func newAllowChecker(
	enabled bool,
	installation ipallow.List,
	record func(context.Context, allowDenial),
) *allowChecker {
	return &allowChecker{
		enabled: enabled, installation: installation, record: record, unavailable: false, switchRead: false,
	}
}

// check answers whether addr is outside the installation list.
func (c *allowChecker) check(ctx context.Context, addr netip.Addr) allowDecision {
	if c == nil || !c.enabled {
		return allowDecision{Scope: "", Denied: false, Unavailable: false}
	}

	// The list is unknown, so the request is denied (fail closed). No client
	// address was refused, so the decision writes no denial entry.
	if c.unavailable {
		return allowDecision{Scope: "", Denied: true, Unavailable: true}
	}

	if c.installation.Contains(addr) {
		return allowDecision{Scope: "", Denied: false, Unavailable: false}
	}

	if c.record != nil {
		c.record(ctx, allowDenial{TokenID: "", Scope: allowScopeInstallation, Address: addr})
	}

	return allowDecision{Scope: allowScopeInstallation, Denied: true, Unavailable: false}
}

// tokenDenial records both an address outside the list and an unreadable
// list. The response names only the scope. The audit entry holds the ID.
func (c *allowChecker) tokenDenial(ctx context.Context, addr netip.Addr, err error) allowDecision {
	var invalid *accesstoken.IPAllowlistError
	var denied *accesstoken.AddressDeniedError
	var id string
	switch {
	case errors.As(err, &invalid):
		id = invalid.TokenID
	case errors.As(err, &denied):
		id = denied.TokenID
	default:
		return allowDecision{Scope: "", Denied: false, Unavailable: false}
	}
	if c != nil && c.record != nil {
		c.record(ctx, allowDenial{Scope: allowScopeToken, Address: addr, TokenID: id})
	}
	return allowDecision{Scope: allowScopeToken, Denied: true, Unavailable: false}
}

// allowlistGate reads the installation list from the settings resource for
// each request and records a refusal. A nil settings service means the server
// has no settings resource, so the installation list is off.
type allowlistRequestGate struct {
	settings *setting.Service
	// shared lets the requests that come at the same time share one read. A nil
	// one reads for each request.
	shared  *sharedAllowRead
	audit   audit.ServerStore
	limiter *denylimit.Limiter
	now     func() time.Time
	logger  *slog.Logger
}

// newAllowlistRequestGate builds the installation list gate of cfg. It
// answers the audit store of the installation scope.
func newAllowlistRequestGate(cfg *settings) (allowlistRequestGate, error) {
	serverAudit, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return allowlistRequestGate{}, err
	}

	return allowlistGateOf(cfg, serverAudit), nil
}

// allowlistGateOf returns the gate of cfg over the audit store of the server
// scope. The gate has its own limiter, never the shared denial limiter.
func allowlistGateOf(cfg *settings, serverAudit audit.ServerStore) allowlistRequestGate {
	return allowlistRequestGate{
		settings: newSettingService(cfg, cfg.namespaceStore),
		shared:   newSharedAllowRead(),
		audit:    serverAudit,
		limiter:  cfg.allowlistLimiter,
		now:      cfg.now,
		logger:   cfg.logger,
	}
}

// listsEnabled answers whether the IP allowlists are on. It reads the one
// switch (ipAllowlist.enabled). The static layer can lock this switch.
func listsEnabled(ctx context.Context, settings *setting.Service) (bool, error) {
	if settings == nil {
		return false, nil
	}
	item, err := settings.Effective(ctx, setting.InstallationScope(), ipallow.SettingEnabled)
	if err != nil {
		return false, fmt.Errorf("read the IP allowlist switch: %w", err)
	}
	return allowSwitchOn(item.Value), nil
}

// allowSwitchOn reports whether the stored value of the switch turns the lists on.
func allowSwitchOn(value string) bool {
	return value == "true"
}

// checker returns the checker of one request, or nil when the request uses
// no credential and starts no sign-in. When a settings read or the parse of
// the stored list fails, the checker fails closed: it denies with an empty
// installation list.
func (g allowlistRequestGate) checker(ctx context.Context, r *http.Request) *allowChecker {
	if g.settings == nil || !allowlistRequest(r) {
		return nil
	}

	record := func(ctx context.Context, denial allowDenial) {
		allowlistAudit{store: g.audit, limiter: g.limiter, now: g.now, logger: g.logger}.record(ctx, r, denial)
	}

	read, err := g.shared.do(ctx, g.readInstallation)
	if err != nil {
		g.logger.WarnContext(ctx, "read the IP allowlist settings",
			slog.Bool("database_unavailable", errors.Is(err, namespace.ErrUnavailable)))
		return failedReadChecker(err, record)
	}

	if !read.enabled {
		off := newAllowChecker(false, ipallow.List{}, record)
		off.switchRead = true

		return off
	}

	on := g.installationChecker(ctx, read.list, record)
	on.switchRead = true

	return on
}

// readInstallation reads the switch and the installation list in one read of the
// settings.
func (g allowlistRequestGate) readInstallation(ctx context.Context) (allowRead, error) {
	var out allowRead

	res, err := g.settings.Get(ctx, setting.InstallationScope())
	if err != nil {
		return out, fmt.Errorf("read the IP allowlist settings: %w", err)
	}

	var hasSwitch, hasList bool

	for i := range res.Items {
		switch res.Items[i].Key {
		case ipallow.SettingEnabled:
			out.enabled, hasSwitch = allowSwitchOn(res.Items[i].Value), true
		case ipallow.SettingInstallation:
			out.list, hasList = res.Items[i].Value, true
		default:
		}
	}

	// Defense in depth: the server declares both settings. This check stays so
	// that a change of the declarations denies and never turns the lists off.
	if !hasSwitch || !hasList {
		return allowRead{list: "", enabled: false}, errAllowlistUndeclared
	}

	return out, nil
}

// errAddressRefused is the refusal of the address of a request after its body.
var errAddressRefused = fmt.Errorf("%w: %w", ipallow.ErrAddressNotAllowed, identity.ErrDenied)

// watchLists repeats the installation check after the body. The checks run in
// order. The second uses the same read as the first, but records a change of
// the switch separately from an address outside the installation list.
func (g allowlistRequestGate) watchLists(ctx context.Context, r *http.Request, addr netip.Addr, first *allowChecker) {
	var current bool
	recheck.Add(ctx, recheck.Check{
		Repeat: func() error {
			checker := g.checker(ctx, r)
			if checker != nil {
				// The watch has the one entry written.
				checker.record = nil
				current = checker.enabled
			}

			switch decision := checker.check(ctx, addr); {
			case decision.Unavailable:
				return fmt.Errorf("read the IP allowlist again: %w", namespace.ErrUnavailable)
			case decision.Denied:
				return errAddressRefused
			default:
				return nil
			}
		},
		Denied: func(error) {
			allowlistAudit{store: g.audit, limiter: g.limiter, now: g.now, logger: g.logger}.record(ctx, r,
				allowDenial{TokenID: "", Scope: allowScopeInstallation, Address: addr})
		},
		Caller: anonymousCaller(), Action: allowlistDenyAction, Object: audit.ServerScope.String(), Reason: "",
	})

	// The token and namespace checks hold the original switch. Require a
	// new request when it changed, even if the installation lets addr pass.
	recheck.Add(ctx, recheck.Check{
		Repeat: func() error {
			if current != first.enabled {
				return identity.ErrDenied
			}

			return nil
		},
		Denied: nil, Caller: anonymousCaller(), Action: allowlistDenyAction, Object: audit.ServerScope.String(),
		Reason: "the IP allowlist switch changed before the end of the request body",
	})
}

// failedReadChecker returns the checker for a failed read of an allowlist
// setting. It denies in each case. When the database does not answer, the
// decision also says so, so that the request gets a 503 that the client can
// retry, not a 403 that names an address that no list refused.
//
// Defense in depth: the denial does not rely on the answer of the caller. The
// checker denies even when a caller ignores the unavailable flag.
func failedReadChecker(err error, record func(context.Context, allowDenial)) *allowChecker {
	checker := newAllowChecker(true, ipallow.List{}, record)
	checker.unavailable = errors.Is(err, namespace.ErrUnavailable)

	return checker
}

// installationChecker returns the checker of the stored installation list
// value. A value that does not decode fails closed: the checker denies with an
// empty installation list.
//
// Defense in depth: the settings layer already ignores a stored value that its
// check refuses, and the API refuses to store one. This check stays so that a
// value from another source, for example a restored backup, cannot open the
// list. An empty list denies every request too. That is the last layer behind
// the refusal of the start and the refusal of the settings change: it does not
// rely on either of them, so a restored backup or a direct write to the
// database cannot make the lists allow every address.
func (g allowlistRequestGate) installationChecker(
	ctx context.Context, value string, record func(context.Context, allowDenial),
) *allowChecker {
	list, err := ipallow.DecodeList(value)
	if err != nil {
		g.logger.WarnContext(ctx, "parse the IP allowlist", slog.String("setting", ipallow.SettingInstallation))

		return newAllowChecker(true, ipallow.List{}, record)
	}

	return newAllowChecker(true, list, record)
}

// allowlistRequest reports whether a request uses a credential or starts a
// sign-in. A health probe, a static asset and a public page use neither, so
// the installation list does not stop them.
func allowlistRequest(r *http.Request) bool {
	// A probe answers from the process state and shows no data. It stays
	// outside the list even with a credential, so that a stopped database
	// cannot turn a readiness answer of 503 into a 403.
	if healthProbeRequest(r) {
		return false
	}

	if r.Header.Get("Authorization") != "" {
		return true
	}

	if strings.HasPrefix(r.URL.Path, "/api/dustpan/v1/sign-in/") ||
		strings.HasPrefix(r.URL.Path, "/api/server/sign-in/") {
		return true
	}

	for _, cookie := range r.Cookies() {
		switch cookie.Name {
		case apidesc.SessionCookie, session.AccessCookie, session.RefreshCookie:
			return true
		default:
		}
	}

	return false
}

// healthProbeRequest reports whether r is a request for a health probe: the
// live probe, the ready probe or the ready probe of one component. It reads
// the decoded path and the escaped path, and both must be a clean probe path
// in exact case, so an encoded slash such as /health%2Fready is no probe.
// The metrics route is no probe.
//
// Defense in depth: the escaped-path check decides, because an encoded form
// of the path is the one that differs from the decoded one. The decoded-path
// check stays so that a change of the escaped-path rules cannot let in a path
// that decodes to a non-probe. It does not rely on the check of the route or
// on the handler.
func healthProbeRequest(r *http.Request) bool {
	return healthProbePath(r.URL.Path) && healthProbePath(r.URL.EscapedPath())
}

// healthProbePath reports whether p is a clean health probe path.
func healthProbePath(p string) bool {
	return workerOnlyPath(p) && p != metricsPath
}

// allowlistAudit writes the denial entries of the installation scope.
type allowlistAudit struct {
	store   audit.ServerStore
	limiter *denylimit.Limiter
	now     func() time.Time
	logger  *slog.Logger
}

// record writes the entry of one denial, within the bound of the limiter. The
// key of the limiter is the scope that refused and the client address, so a
// client outside the list writes one entry for each window and each later
// refusal only adds to the count that the next entry carries. The limiter
// limits the entry only: the caller answers the 403 in each case. A failed
// append writes one WARN line and gives the write back to the limiter.
//
// Defense in depth: the list check does not rely on a rate limit of the
// listener or a proxy to keep the audit log small.
func (a allowlistAudit) record(ctx context.Context, r *http.Request, denial allowDenial) {
	if a.store == nil {
		return
	}

	key := denylimit.Key{
		Principal: denial.Address.String(), Action: allowlistDenyAction,
		Kind: string(denial.Scope), Scope: audit.ServerScope,
	}

	decision := denylimit.Decision{Write: true, Suppressed: 0, Overflow: false, Network: "", First: "", Flush: nil}
	if a.limiter != nil {
		decision = a.limiter.Allow(key)
	}

	a.writePendings(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	entry := allowlistDenialEntry(a.now, r, denial)

	switch {
	case decision.Overflow:
		entry = a.overflowEntry(decision.Suppressed)
	case decision.Suppressed > 0:
		entry.Reason = fmt.Sprintf("%s; %d further refusals in the last window were not recorded one by one",
			entry.Reason, decision.Suppressed)
	default:
	}

	if !a.append(ctx, entry, denial.Scope) && a.limiter != nil {
		a.limiter.Release(key, decision)
	}
}

// flush writes the counts that the limiter still holds. The server calls it
// once at shutdown.
func (a allowlistAudit) flush(ctx context.Context) {
	if a.store == nil || a.limiter == nil {
		return
	}

	a.writePendings(ctx, a.limiter.Drain())
}

// writePendings writes the counts of pendings that carry the action of this
// gate, the aggregate mark of a client address, or the overflow mark. It skips
// the count of any other key, because the entry has the label of this gate.
//
// Defense in depth: the gate has its own limiter, so a foreign key does not
// get here; the action filter stays so that a shared limiter cannot give the
// count of another adapter the wrong label. The aggregate clause also stays:
// it holds if the count of keys for each address, or the start of the
// aggregate key, changes. The tests of the gate and its limiter do not rely
// on this filter.
func (a allowlistAudit) writePendings(ctx context.Context, pendings []denylimit.Pending) {
	for i := range pendings {
		pending := &pendings[i]
		ours := pending.Key.Action == allowlistDenyAction || pending.Key.Action == denylimit.AggregateMark

		if !pending.Overflow && !ours {
			continue
		}

		a.append(ctx, a.pendingEntry(*pending), allowScope(pending.Key.Kind))
	}
}

// pendingEntry returns the entry that carries a count of refusals that the
// limiter held back.
func (a allowlistAudit) pendingEntry(pending denylimit.Pending) audit.Entry {
	if pending.Overflow {
		return a.overflowEntry(pending.Suppressed)
	}

	scope := allowScope(pending.Key.Kind)
	if pending.Key.Kind == denylimit.AggregateMark {
		scope = ""
	}

	address, err := netip.ParseAddr(pending.Key.Principal)
	if err != nil {
		address = netip.Addr{}
	}

	entry := allowlistDenialEntry(a.now, nil, allowDenial{TokenID: "", Scope: scope, Address: address})
	entry.Reason = fmt.Sprintf(
		"%d further refusals in the last window were not recorded one by one",
		pending.Suppressed,
	)

	return entry
}

// overflowEntry returns the entry that stands for the refusals of client
// addresses that the limiter had no room to track.
func (a allowlistAudit) overflowEntry(suppressed int) audit.Entry {
	entry := allowlistDenialEntry(a.now, nil, allowDenial{TokenID: "", Scope: "", Address: netip.Addr{}})
	entry.Object = "refusals of untracked client addresses"
	entry.Reason = fmt.Sprintf(
		"%d refusals were not recorded one by one: too many client addresses in one window",
		suppressed,
	)

	return entry
}

// append writes entry and reports whether it was stored.
func (a allowlistAudit) append(ctx context.Context, entry audit.Entry, scope allowScope) bool {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), allowlistAuditTimeout)
	defer cancel()

	if _, err := a.store.AppendServer(writeCtx, entry); err != nil {
		a.logger.WarnContext(ctx, "append the IP allowlist denial", slog.String("scope", string(scope)),
			slog.Bool("database_unavailable", errors.Is(err, namespace.ErrUnavailable)))

		return false
	}

	return true
}

// allowlistDenyAction is the audit action of a refusal by an IP allowlist.
const allowlistDenyAction = "installation:deny-ip-allowlist"

// allowlistDenialEntry returns the security entry of one refusal. The entry
// holds the scope that refused and the recorded client address, never the
// list or a credential.
func allowlistDenialEntry(now func() time.Time, r *http.Request, denial allowDenial) audit.Entry {
	at := time.Now()
	if now != nil {
		at = now()
	}

	channel := audit.NormalizeChannel("")
	if r != nil {
		channel = sessionauth.AuditChannel(r, "Dustpan-Channel")
	}

	facts := requestfacts.Read(r, channel)

	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       "anonymous",
		IDPSubject:    "",
		TokenID:       denial.TokenID,
		Action:        allowlistDenyAction,
		Object:        string(denial.Scope),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      denial.Address.String(),
		UserAgent:     facts.UserAgent(),
		Channel:       facts.Channel(),
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeDenied,
		RequestID:     facts.RequestID(),
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "the client address is outside an IP allowlist",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// requestCaller finds the caller of a request after the installation list
// lets the client address in.
type requestCaller struct {
	acceptsBasic func(*http.Request) bool
	authn        identity.Authenticator
	allow        allowlistRequestGate
	jobRoutes    jobRouteGate
	// late writes the entry of a refusal after the body of a request.
	late lateRefusalAudit
}

// admission is the result of admit: the caller of the request, or a refusal
// that admit already answered.
type admission struct {
	caller   identity.Principal
	signedIn bool
	refused  bool
	// switchRead is true when admit read the switch without an error.
	// switchOn is the value that it read.
	switchRead bool
	switchOn   bool
}

// withSwitch returns r with the switch value that admit read in its context,
// so that the IP allowlist gate of the object checks does not read the switch
// again. It returns r when admit read no switch, or the read failed.
func (a admission) withSwitch(r *http.Request) *http.Request {
	if !a.switchRead {
		return r
	}

	return r.WithContext(allowlistswitch.With(r.Context(), a.switchOn))
}

// appendSubject adds the subject of a signed-in caller to the attributes of the
// request log line.
func (a admission) appendSubject(attrs []slog.Attr) []slog.Attr {
	if !a.signedIn {
		return attrs
	}

	return append(attrs, slog.String("subject", a.caller.Subject))
}

// admit checks the installation list before the credential is used, so a
// refused request writes no sign-in entry and reads no token. A refused
// request gets its 403 here. Otherwise admit answers the caller of the
// request and warns about a token that expires soon. A health probe path is
// outside the list and has no authentication: admit answers no caller for it
// and never reads a token.
func (c requestCaller) admit(
	w http.ResponseWriter, r *http.Request, addr netip.Addr, logger *slog.Logger,
) admission {
	ctx := r.Context()
	var tokenCheck *allowChecker

	// A probe path is outside the list and also has no authentication. A
	// token from an address that the list refuses must not reach the token
	// store, where a successful check would update its last-used time.
	if healthProbeRequest(r) {
		var none identity.Principal

		return admission{caller: none, signedIn: false, refused: false, switchRead: false, switchOn: false}
	}

	var read, on bool

	if checker := c.allow.checker(ctx, r); checker != nil {
		read, on = checker.switchRead, checker.enabled

		if decision := checker.check(ctx, addr); decision.Denied {
			writeAllowlistDenial(ctx, w, logger, decision)

			var none identity.Principal

			return admission{caller: none, signedIn: false, refused: true, switchRead: false, switchOn: false}
		}

		tokenCheck = checker

		c.allow.watchLists(ctx, r, addr, checker)
	}

	// The authenticator checks the list of the same row as the digest.
	// The request gate caches its answer for the adapter of this request.
	ctx = accesstoken.WithTokenAddress(ctx, addr, tokenCheck != nil && tokenCheck.enabled)
	caller, err := c.callerForRequest(ctx, r)
	if decision := tokenCheck.tokenDenial(ctx, addr, err); decision.Denied {
		writeAllowlistDenial(ctx, w, logger, decision)
		var refused admission
		refused.refused = true
		return refused
	}

	signedIn := err == nil && caller.Subject != ""
	if signedIn {
		now := c.allow.now
		if now == nil {
			now = time.Now
		}
		warnTokenExpiry(w, caller, now())
	}

	return admission{caller: caller, signedIn: signedIn, refused: false, switchRead: read, switchOn: on}
}

// writeAllowlistDenial writes the answer of a denial. A refusal gets a 403
// with the code of the catalog and a message that names the scope that
// refused. The scope is one of the fixed values of allowScope, never text of
// the request. A stopped database gets a 503 that the client can retry.
func writeAllowlistDenial(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, decision allowDecision) {
	writer := problem.Writer{Logger: logger, KeepDenied: nil, Classify: nil}

	// A database that does not answer is no refusal of an address: answer the
	// 503 of every other route, so the client tries again.
	if decision.Unavailable {
		writer.WriteProblem(ctx, w, problem.StoreUnavailable())

		return
	}

	writer.WriteProblem(ctx, w, problem.New(
		http.StatusForbidden, errcode.AccessIPNotAllowed,
		"the address is outside the IP allowlist of the "+string(decision.Scope),
	))
}
