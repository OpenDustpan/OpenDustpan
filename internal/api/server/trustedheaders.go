package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	rules  []headerauth.Rule
}

// headerRuleCache keeps the last headerRules. The zero value is empty. The
// field failedAt is the time of the last failed read while there is no last
// answer; the mutex guards it.
type headerRuleCache struct {
	failedAt time.Time
	last     atomic.Pointer[headerRules]
	reading  sync.Mutex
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

		rules, ok := h.headerRules(r.Context())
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
func (h *Handler) headerRules(ctx context.Context) ([]headerauth.Rule, bool) {
	c := h.headers

	last := c.last.Load()
	if last != nil && h.signIn.sessions.Now().Sub(last.readAt).Abs() < headerRulesAge {
		return last.rules, true
	}

	if last == nil {
		c.reading.Lock()
	} else if !c.reading.TryLock() {
		return last.rules, true
	}

	defer c.reading.Unlock()

	// Another request can have read the providers while this one waited.
	if again := c.last.Load(); again != last {
		return again.rules, true
	}

	return h.readHeaderRules(ctx, last)
}

// readHeaderRules reads the providers and keeps the answer. The caller holds
// the mutex of the cache, and last is the last answer, or nil.
func (h *Handler) readHeaderRules(ctx context.Context, last *headerRules) ([]headerauth.Rule, bool) {
	c, now := h.headers, h.signIn.sessions.Now()

	if last == nil && !c.failedAt.IsZero() && now.Sub(c.failedAt).Abs() < headerRulesRetry {
		return nil, false
	}

	// The answer serves other requests too, so the end of this request does not
	// stop the read.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), headerRulesTimeout)
	defer cancel()

	providers, err := h.signIn.admin.List(ctx)

	switch {
	case err == nil:
		next := &headerRules{readAt: now, rules: rulesOf(providers)}
		c.last.Store(next)

		return next.rules, true
	case last == nil:
		c.failedAt = now

		h.logger.ErrorContext(ctx, "the first read of the header providers failed; the server refuses requests",
			slog.String("error", err.Error()))

		return nil, false
	default:
		h.logger.WarnContext(ctx, "the read of the header providers failed; the server keeps the last list",
			slog.String("error", err.Error()))
		c.last.Store(&headerRules{readAt: now, rules: last.rules})

		return last.rules, true
	}
}

// rulesOf returns the rule of each enabled header provider.
func rulesOf(providers []session.ProviderConfig) []headerauth.Rule {
	var rules []headerauth.Rule

	for i := range providers {
		if p := &providers[i]; p.Mode == session.ModeHeader && p.Enabled {
			rules = append(rules, headerauth.Rule{
				ProviderID: p.ID, Header: p.HeaderName, TrustedProxies: p.HeaderTrustedProxies,
			})
		}
	}

	return rules
}
