package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/headerauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// Bounds of the read of the header providers.
const (
	// headerRulesAge is the longest time between a change of a provider and its
	// effect on the removal of the headers, while the providers can be read. A
	// sign-in reads its provider again, so it refuses a removed proxy at once. A
	// new proxy works after the next read here.
	headerRulesAge = 10 * time.Second
	// headerRulesRetry is the time after a failed first read in which the server
	// refuses requests and does not read again.
	headerRulesRetry = time.Second
	// headerRulesTimeout bounds one read.
	headerRulesTimeout = 2 * time.Second
)

// probePrefix starts the paths of the probes. Their handlers read no header,
// and a probe must not wait for a read of the store.
const probePrefix = "/health/"

// headerRules are the names of the trusted headers and their proxies, as of the
// last read.
type headerRules struct {
	readAt time.Time
	// broken is the text of damagedText for the providers of this read.
	broken string
	rules  []headerauth.Rule
}

// headerRuleCache keeps the last headerRules. The channel reading has the
// capacity 1: the request that puts a value in it reads the providers, and the
// value guards failedAt, the end of the last failed read while there is no last
// answer. It is no mutex, so that a request that waits stops when it ends.
type headerRuleCache struct {
	failedAt time.Time
	last     atomic.Pointer[headerRules]
	reading  chan struct{}
}

// newHeaderRuleCache returns an empty cache.
func newHeaderRuleCache() *headerRuleCache {
	return &headerRuleCache{
		failedAt: time.Time{}, last: atomic.Pointer[headerRules]{}, reading: make(chan struct{}, 1),
	}
}

// newDamage reports whether n has a damaged provider that last, the answer
// before it or nil, did not have in the same way.
func (n *headerRules) newDamage(last *headerRules) bool {
	return n.broken != "" && (last == nil || last.broken != n.broken)
}

// strippedKey carries the *strippedHeaders of a request.
type strippedKey struct{}

// strippedHeaders are the providers whose header the server removed from a
// request. Recorded is true when a sign-in wrote the audit entry.
type strippedHeaders struct {
	providers []string
	recorded  atomic.Bool
}

// RemoveUntrustedHeaders returns a handler that removes the header of each
// enabled header provider from a request, unless the connection comes from a
// proxy of a provider that reads this header. Then it calls next. It writes one
// audit entry for a removed header, within the bound of the denial limiter, with
// the address of the connection. When the request is a sign-in that the server
// refuses for this reason, the sign-in writes the entry.
//
// Defense in depth: the sign-in method checks the address of the connection and
// the signature too. This removal stays so that no other handler, and no handler
// of a later version, can read a header that a client forged. It does not rely
// on the sign-in method.
func (h *Handler) RemoveUntrustedHeaders(next http.Handler) http.Handler {
	if h.signIn == nil || h.signIn.admin == nil {
		return next
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, probePrefix) {
			next.ServeHTTP(w, r)

			return
		}

		peer := headerauth.PeerOf(r)

		rules, ok := h.headerRules(r)
		if !ok {
			h.refuseUnreadHeaders(w, r)

			return
		}

		removed := headerauth.Strip(r, peer, rules)
		if len(removed) == 0 {
			next.ServeHTTP(w, r)

			return
		}

		mark := &strippedHeaders{providers: removed, recorded: atomic.Bool{}}
		r = r.WithContext(context.WithValue(r.Context(), strippedKey{}, mark))

		// The entry comes after the handler, because only the sign-in route
		// knows whether it wrote its own. The defer writes it after a panic too.
		defer func() {
			if !mark.recorded.Load() {
				h.recordRemovedHeader(r, peer, removed)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

// refuseUnreadHeaders answers 503 and writes one audit entry, within the bound
// of the denial limiter.
func (h *Handler) refuseUnreadHeaders(w http.ResponseWriter, r *http.Request) {
	var p identity.Principal

	p.Subject = "sign-in:header"

	h.guard.RecordKeyed(r.Context(), r, p, denials.Denial{
		Action: identity.Action(session.ActionSignIn), Object: identity.ServerObject(),
		Reason:       "the server cannot read the sign-in providers, so it does not know which headers to remove",
		ReasonWithin: nil, Window: 0,
	}, denials.KeyHint{Code: errcode.SignInProvidersUnavailable, ByClient: false})
	h.writeCoded(r.Context(), w,
		failCoded(http.StatusServiceUnavailable, "the server cannot read the sign-in providers: try again later",
			errcode.SignInProvidersUnavailable))
}

// recordRemovedHeader writes the audit entry of a request whose header the
// server removed. The key of the limiter holds the client and the first
// provider of removed, whose ID comes from the settings and never from the
// request.
func (h *Handler) recordRemovedHeader(r *http.Request, peer netip.Addr, removed []string) {
	var p identity.Principal

	p.Subject = "sign-in:" + removed[0]

	from := "an unknown address"
	if peer.IsValid() {
		from = peer.String()
	}

	h.guard.RecordKeyed(r.Context(), r, p, denials.Denial{
		Action: identity.Action(session.ActionSignIn), Object: identity.ServerObject(),
		Reason: fmt.Sprintf("%s: removed the header of the sign-in provider %s from a request; peer %s",
			errcode.SignInUntrustedProxy, strings.Join(removed, ", "), from),
		ReasonWithin: nil, Window: 0,
	}, denials.KeyHint{Code: errcode.SignInUntrustedProxy + ":" + removed[0], ByClient: true})
}

// takeStripped reports whether the server removed the header of the provider id
// from r. The caller then refuses the sign-in and writes the audit entry, so
// that RemoveUntrustedHeaders writes none.
func takeStripped(r *http.Request, id string) bool {
	mark, ok := r.Context().Value(strippedKey{}).(*strippedHeaders)
	if !ok || !slices.Contains(mark.providers, id) {
		return false
	}

	mark.recorded.Store(true)

	return true
}

// headerRules returns the header of each enabled header provider and its
// proxies. It reads the providers at most once in headerRulesAge. While one
// request reads them, the others use the last answer. A read that fails keeps
// the last answer and writes a WARN line. Before the first good read there is no
// answer to keep, and headerRules returns false: a request must not pass with a
// header that nothing checked.
func (h *Handler) headerRules(r *http.Request) ([]headerauth.Rule, bool) {
	last := h.headers.last.Load()
	if last != nil && h.signIn.sessions.Now().Sub(last.readAt).Abs() < headerRulesAge {
		return last.rules, true
	}

	next, damage := h.nextHeaderRules(r, last)
	if next == nil {
		return nil, false
	}

	// The request gave the right to read back, so a slow audit log holds this
	// request only.
	if damage {
		h.reportDamaged(r.Context(), next.broken)
	}

	return next.rules, true
}

// nextHeaderRules returns the answer after last, which is too old or nil. It
// returns nil when there is no answer. The second result is true when the caller
// must report the damaged providers of the answer.
func (h *Handler) nextHeaderRules(r *http.Request, last *headerRules) (*headerRules, bool) {
	c := h.headers

	// With an answer to keep, a request does not wait for the reader.
	if last != nil && !c.tryEnter() {
		return last, false
	}

	if last == nil && !c.waitEnter(r.Context()) {
		return nil, false
	}

	defer func() { <-c.reading }()

	// Another request can have read the providers while this one waited.
	if again := c.last.Load(); again != last {
		return again, false
	}

	next := h.readHeaderRules(r, last)
	if next == nil {
		return nil, false
	}

	damage := next.newDamage(last)

	return next, damage
}

// tryEnter takes the right to read the providers, unless another request has it.
func (c *headerRuleCache) tryEnter() bool {
	select {
	case c.reading <- struct{}{}:
		return true
	default:
		return false
	}
}

// waitEnter waits for the right to read the providers. It returns false when ctx
// ends first.
func (c *headerRuleCache) waitEnter(ctx context.Context) bool {
	select {
	case c.reading <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// readHeaderRules reads the providers and keeps the answer. The caller entered
// the cache, and last is the last answer, or nil.
func (h *Handler) readHeaderRules(r *http.Request, last *headerRules) *headerRules {
	c, now := h.headers, h.signIn.sessions.Now()

	if last == nil && !c.failedAt.IsZero() && now.Sub(c.failedAt).Abs() < headerRulesRetry {
		return nil
	}

	// The answer serves other requests too, so the end of this request does not
	// stop the read.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), headerRulesTimeout)
	defer cancel()

	providers, err := h.signIn.admin.List(ctx)

	switch {
	case err == nil:
		next := &headerRules{readAt: now, broken: damagedText(providers), rules: rulesOf(providers)}
		c.last.Store(next)

		return next
	case last == nil:
		// The time after the read: a read that ran into its time limit is older than
		// the retry time at its start, and each request that waits would read again.
		c.failedAt = h.signIn.sessions.Now()

		faultlog.LogFault(ctx, h.logger, "the first read of the header providers failed; the server refuses requests",
			faultlog.Cause(err), "sign-in.read-providers")

		return nil
	default:
		h.logger.WarnContext(ctx, "the read of the header providers failed; the server keeps the last list",
			slog.String("error", err.Error()))

		next := &headerRules{readAt: now, broken: last.broken, rules: last.rules}
		c.last.Store(next)

		return next
	}
}

// rulesOf returns the rule of each enabled header provider. A damaged provider
// trusts no proxy, also while it is disabled, so each header that it could read
// is removed for each client, unless the client is a proxy of a sound provider.
// Its mode can be damaged too, so this applies to each mode.
func rulesOf(providers []session.ProviderConfig) []headerauth.Rule {
	var rules []headerauth.Rule

	for i := range providers {
		p := &providers[i]

		if p.Validate() != nil {
			for _, name := range p.ForgeableHeaders() {
				rules = append(rules, headerauth.Rule{ProviderID: p.ID, Header: name, TrustedProxies: nil})
			}

			continue
		}

		if p.Mode == session.ModeHeader && p.Enabled {
			rules = append(rules, headerauth.Rule{
				ProviderID: p.ID, Header: p.HeaderName, TrustedProxies: p.HeaderTrustedProxies,
			})
		}
	}

	return rules
}

// damagedCommand is the command that gives an operator on the server host a way
// in, with no provider, password or passkey.
const damagedCommand = "opendustpan host create-temp-admin --reason <text> <person>"

// damagedText names each damaged provider with its reason, or returns "".
func damagedText(providers []session.ProviderConfig) string {
	var out []string

	for i := range providers {
		if err := providers[i].Validate(); err != nil {
			out = append(out, fmt.Sprintf("%s: %v", providers[i].ID, err))
		}
	}

	return strings.Join(out, "; ")
}

// wayInText names the way in for the operator when nobody else can sign in:
// damage does not turn the password sign-in on.
const wayInText = "If nobody can sign in, run " + damagedCommand + " on the server host"

// damagedReason returns the audit reason for the damaged providers in text,
// inside limit bytes. A long text gets shorter, and the command stays.
func damagedReason(text string, limit int) string {
	const start, end = "a stored sign-in provider is damaged and signs nobody in: ", ". " + wayInText

	return start + denials.Clean(text, max(0, limit-len(start)-len(end))) + end
}

// reportDamaged writes one ERROR line and one audit entry for the damaged
// providers in text. The caller calls it when the text changes, not for each
// request. The entry holds no fact of the request that started the read: the
// report is not about that request, and a client chose its path.
func (h *Handler) reportDamaged(ctx context.Context, text string) {
	// The end of the request that started the read does not stop the report.
	ctx = context.WithoutCancel(ctx)

	// The line holds no stored text. The audit entry names the provider.
	faultlog.LogFault(ctx, h.logger,
		"damaged sign-in provider; if nobody can sign in, run opendustpan host create-temp-admin on the server host",
		faultlog.CauseUnclassified, "sign-in.damaged-provider")

	var p identity.Principal

	p.Subject = "sign-in:header"

	h.guard.RecordKeyed(ctx, nil, p, denials.Denial{
		Action:       identity.Action(session.ActionSignIn),
		Object:       identity.ServerObject(),
		Reason:       "",
		ReasonWithin: func(limit int) string { return damagedReason(text, limit) },
		Window:       0,
	}, denials.KeyHint{Code: "damaged-provider", ByClient: false})
}
