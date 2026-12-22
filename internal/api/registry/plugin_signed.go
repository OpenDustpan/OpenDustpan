package registry

import (
	"errors"
	"net/http"
	"regexp"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/identity"
)

// The signed plugin download route. The Pulumi CLI gets the path with the
// token from the registry lookup and appends the archive name.
const (
	pluginDownloadsPath = v1Prefix + "/plugin-downloads/{token}/{file}"
	// archiveSHA256Header names the SHA-256 that the server checked before it
	// sent the first byte of a plugin archive.
	archiveSHA256Header = "X-Dustpan-Archive-Sha256"
	// signedURLGateSubject is the subject of the audit entry of a refused
	// signed URL: the route has no signed-in principal.
	signedURLGateSubject = "registry-plugin-url"
	// signedURLRetryAfter is the wait in seconds that a 503 of the session key
	// ring names.
	signedURLRetryAfter = "60"
)

var (
	// signedTokenRE is the allowlist of the token segment: the prefix and the
	// characters of a token. The handler checks the length too.
	signedTokenRE = regexp.MustCompile(`^pu1\.[a-z0-9-]{1,40}\.[A-Za-z0-9_-]{1,1000}\.[A-Za-z0-9_-]{43}$`)
	// signedFileRE is the allowlist of the archive name.
	signedFileRE = regexp.MustCompile(
		`^pulumi-resource-[a-z0-9-]{1,64}-v[0-9A-Za-z.-]{1,64}-[a-z0-9]{1,32}-[a-z0-9]{1,32}\.tar\.gz$`,
	)
)

// signedPluginRoute makes the row of the signed plugin download. It needs no
// sign-in: the signature of the path is the authorization, and the service
// authorizes the principal that asked for the URL again.
func (h *Handler) signedPluginRoute() Route {
	return Route{
		Method: http.MethodGet, Path: pluginDownloadsPath, Scope: route.ScopePublic, Actions: nil, Resolve: nil,
		Serve: h.downloadSignedPlugin, IdempotencyKey: false, NotFoundOnDeniedRead: false, Answer: nil,
	}
}

// downloadSignedPlugin serves GET /api/dustpan/v1/plugin-downloads/{token}/{file}.
// It reads no Authorization header.
func (h *Handler) downloadSignedPlugin(
	w http.ResponseWriter,
	r *http.Request,
	_ identity.Principal,
	_ identity.Object,
) {
	ctx := r.Context()
	token, file := r.PathValue("token"), r.PathValue("file")

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	// Defense in depth: the signer checks the form of the token and of the
	// archive name too. This check stays so that a token outside the form
	// never reaches the session key ring or the service. It does not rely on
	// the signer.
	if !signedTokenRE.MatchString(token) || len(token) > pluginurl.MaxTokenBytes || !signedFileRE.MatchString(file) {
		h.refuseSignedPlugin(w, r, pluginurl.ErrURLMalformed)

		return
	}

	v, err := h.service.VerifyPluginURL(ctx, token, file)
	if err != nil {
		h.refuseSignedPlugin(w, r, err)

		return
	}

	// The facts of the request (address, agent, request ID) go into the
	// entries of the download. The service sets the principal of the URL.
	var issuer identity.Principal

	archive, req, err := h.service.OpenSignedPluginArchive(ctx, v, callerOf(r, issuer).By)
	if err != nil {
		if errors.Is(err, service.ErrNoSigner) {
			h.refuseSignedPlugin(w, r, err)

			return
		}

		h.writePluginRefusal(ctx, w, req, err)

		return
	}

	h.sendAndClosePluginArchive(ctx, w, archive)
}

// refuseSignedPlugin answers a signed download that does not verify: 403 with
// a denied audit entry through the denial limiter, or 503 when the server
// cannot check the URL now. The entry and the answer hold no part of the
// token: a field of an unchecked token is not a fact.
func (h *Handler) refuseSignedPlugin(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()

	var gate identity.Principal

	gate.Subject = signedURLGateSubject

	reason := signedRefusalReason(err)
	h.guard.RecordKeyed(ctx, r, gate, refusal.Denial{
		Action: identity.ActionRegistryRead, Object: identity.ServerObject(), Reason: reason,
		ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: errcode.RegistrySignatureInvalid, ByClient: true})

	if !errors.Is(err, pluginurl.ErrSignatureInvalid) {
		w.Header().Set("Retry-After", signedURLRetryAfter)
		h.writeError(ctx, w, problem.Fixed(http.StatusServiceUnavailable, errcode.SecretKeyNotConfigured,
			"the server cannot check a plugin download URL now: try again after the Retry-After time"))

		return
	}

	h.writeError(ctx, w, problem.Fixed(http.StatusForbidden, errcode.RegistrySignatureInvalid,
		"the plugin download URL is not valid or has expired: run pulumi plugin install again"))
}

// signedRefusalReason returns the fixed reason of the audit entry of err: the
// text of a reason sentinel, or a fixed text for every other error.
func signedRefusalReason(err error) string {
	for _, reason := range []error{
		pluginurl.ErrURLMalformed, pluginurl.ErrURLKeyUnknown, pluginurl.ErrURLMAC, pluginurl.ErrURLExpired,
		pluginurl.ErrURLFileMismatch,
	} {
		if errors.Is(err, reason) {
			return reason.Error()
		}
	}

	if errors.Is(err, service.ErrNoSigner) {
		return service.ErrNoSigner.Error()
	}

	return pluginurl.ErrUnavailable.Error()
}
