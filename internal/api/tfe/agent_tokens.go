package tfe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// maxPoolIDLength bounds the pool ID in the path of the agent token route.
// The server makes each pool ID with the prefix and 20 random characters.
const maxPoolIDLength = 64

// agentRefusalReason is the reason of the audit entry of a refused agent token
// create.
const agentRefusalReason = "TFE agent token refused: a runner joins a pool with a one-use join token"

// agentRefusalKey is the code of the limiter key of the refusal entry, so that a
// flood of refusals of the grant cannot hide the refusal of the token.
const agentRefusalKey = "tfe-agent-token"

// errNoPoolLookup reports a handler with no pool lookup. The route then
// refuses each request with 500.
var errNoPoolLookup = errors.New("the server keeps no runner pools")

// validPoolID reports whether id has the shape of a runner pool ID: the pool
// prefix, then 1 or more lowercase ASCII letters and digits, at most
// maxPoolIDLength bytes in total.
func validPoolID(id string) bool {
	rest, ok := strings.CutPrefix(id, runner.PoolIDPrefix)
	if !ok || rest == "" || len(id) > maxPoolIDLength {
		return false
	}

	for i := range len(rest) {
		c := rest[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}

	return true
}

// resolvePoolID returns the namespace of the runner pool whose ID is the id
// path value. An ID that is not a pool ID fails with runner.ErrNotFound
// before the lookup runs, as an unknown pool does. A nil lookup fails with
// errNoPoolLookup.
func (h *Handler) resolvePoolID(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	id := r.PathValue("id")
	if !validPoolID(id) {
		return identity.Object{}, fmt.Errorf("pool ID: %w", runner.ErrNotFound)
	}

	if h.pools == nil {
		return identity.Object{}, errNoPoolLookup
	}

	pool, err := h.pools.Pool(r.Context(), id)
	if err != nil {
		return identity.Object{}, fmt.Errorf("read pool: %w", err)
	}

	// The row comes from the store: a pool of another ID or with a namespace
	// name that is not valid is refused, never used.
	ns, err := namespace.ParseName(pool.Namespace.String())
	if err != nil || pool.ID != id {
		return identity.Object{}, fmt.Errorf("pool %s: %w", id, errBadPoolRow)
	}

	return identity.NamespaceObject(ns), nil
}

// errBadPoolRow reports a pool that the lookup answered with another ID or
// with a namespace name that is not valid.
var errBadPoolRow = errors.New("the pool lookup answered a pool that is not valid")

// enforceRunnerPool serves a route of ScopeRunnerPool: it authenticates,
// resolves the namespace of the pool, authorizes every declared action on
// that namespace, and only then calls the handler. An unknown pool answers
// 404, a refusal answers 403, and every other error answers 500.
func (h *Handler) enforceRunnerPool(route Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		p, _, err := h.authenticateRoute(r, ScopeAuthorized)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		obj, err := route.Resolve(w, r)
		if err != nil {
			h.writePoolLookupError(ctx, w, err)

			return
		}

		if err := h.checkPoolAddress(ctx, r, p, obj); err != nil {
			h.writePoolLookupError(ctx, w, err)

			return
		}

		for _, action := range route.Actions {
			if err := h.guard.Authorize(ctx, r, p, action, obj); err != nil {
				h.writePoolDenied(ctx, w, action, err)

				return
			}
		}

		route.Serve(w, r, p, obj)
	}
}

// checkPoolAddress refuses an address outside the IP allowlist of the namespace
// of a pool, before the policy, with the error of an unknown pool: the path
// names no namespace, so the lookup comes first, and another answer would tell
// that the pool exists. The audit entry holds the real reason. A gate that
// cannot decide returns its error.
//
// Defense in depth: the authorizer checks the allowlist too, and
// writePoolDenied hides that refusal. This check stays so that a caller that
// the policy refuses gets the same answer.
func (h *Handler) checkPoolAddress(
	ctx context.Context, r *http.Request, p identity.Principal, obj identity.Object,
) error {
	if h.addressGate == nil {
		return nil
	}

	err := h.addressGate.CheckAddress(ctx, obj.Namespace())
	if err == nil {
		return nil
	}

	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionNamespaceRead, Object: obj, Reason: refusal.ReasonFor(err),
		ReasonWithin: nil, Window: 0,
	})

	if errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("pool address: %w", runner.ErrNotFound)
	}

	return fmt.Errorf("check address: %w", err)
}

// writePoolLookupError answers the error of the pool lookup: the JSON:API
// not-found for an unknown pool, and 500 for every other error. The 500 logs
// the cause and never the text of the error.
func (h *Handler) writePoolLookupError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, runner.ErrNotFound) {
		h.writeClassError(ctx, w, errorClass{
			status: http.StatusNotFound, title: notFoundTitle, detail: notFoundDetail,
			code: errcode.RunnerNotFound, args: nil,
		})

		return
	}

	faultlog.LogInternal(ctx, h.logger, "pool lookup failed", faultlog.Cause(err), "")
	h.writeInternal(ctx, w)
}

// writePoolDenied answers a refused action on the namespace of a pool: the 404
// of an unknown pool for an address that the IP allowlist refuses, 403 for
// every other refusal, never the hidden 404, and 500 for an Authorizer that cannot
// decide. The detail names the action and not the namespace, so a caller
// without the grant does not learn the namespace of the pool.
func (h *Handler) writePoolDenied(ctx context.Context, w http.ResponseWriter, action identity.Action, err error) {
	if !errors.Is(err, identity.ErrDenied) {
		h.writeError(ctx, w, fmt.Errorf("authorize %s: %w", action, err))

		return
	}

	if errors.Is(err, ipallow.ErrAddressNotAllowed) {
		h.writePoolLookupError(ctx, w, runner.ErrNotFound)

		return
	}

	h.writeClassError(ctx, w, errorClass{
		status: http.StatusForbidden, title: titleForbidden,
		detail: errcode.ForbiddenText(err,
			"forbidden: the action "+string(action)+" on the namespace of the runner pool was refused"),
		code: errcode.Forbidden(err), args: nil,
	})
}

// refuseAgentToken refuses the agent token create of the tool. It writes the
// audit entry of the refusal and answers 403 with the route that creates a
// join token for the pool. It stores no token.
func (h *Handler) refuseAgentToken(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	id := r.PathValue("id")
	ns := obj.Namespace()

	// Defense in depth: the resolver checks the pool ID and the namespace
	// too; this check stays so that a new route or resolver cannot put a bad
	// value into the answer or the audit entry.
	if _, err := namespace.ParseName(ns.String()); err != nil || !validPoolID(id) || !obj.IsNamespace() {
		faultlog.LogInternal(ctx, h.logger, "agent token refusal without a pool", faultlog.CauseUnclassified, "")
		h.writeInternal(ctx, w)

		return
	}

	h.guard.RecordKeyed(ctx, r, p, refusal.Denial{
		Action: identity.ActionNamespaceManageRunners, Object: obj, Reason: agentRefusalReason,
		ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: agentRefusalKey, ByClient: false})

	route := "POST /api/dustpan/v1/namespaces/" + ns.String() + "/runner-pools/" + id + "/join-tokens"

	h.writeClassError(ctx, w, errorClass{
		status: http.StatusForbidden, title: titleForbidden,
		detail: "TFE agent tokens are refused: a runner joins a pool with a one-use join token. " +
			"To create a join token, send " + route,
		code: errcode.RunnerTFEAgentTokenRefused,
		args: []errcode.Value{errcode.Identifier("namespace", ns.String()), errcode.Identifier("pool", id)},
	})
}
