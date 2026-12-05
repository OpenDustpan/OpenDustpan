package registry

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// WriteError writes the answer of err as a handler of the API does, so the
// external tests check the code and the arguments of an error that no request
// of the test reaches.
func WriteError(ctx context.Context, w http.ResponseWriter, err error) {
	var h Handler

	h.logger = slog.New(slog.DiscardHandler)
	h.writeError(ctx, w, err)
}

// CallerEntry returns the audit entry template that the registry routes write
// for a request r of the principal p.
func CallerEntry(r *http.Request, p identity.Principal) audit.Entry {
	return callerOf(r, p).By
}

// ParseProviderPageToken returns the cursor name of a provider page token, as
// the provider list reads it.
func ParseProviderPageToken(raw string, ns namespace.Name) (string, error) {
	return parseProviderToken(raw, ns)
}

// ParseModulePageToken returns the cursor key of a module page token, as the
// module list reads it.
func ParseModulePageToken(raw string, ns namespace.Name) (string, error) {
	return parseModuleToken(raw, ns)
}

// PluginFileLengthAllowed reports whether a file name of the plugin download
// route is within the length bound, for the external test that proves the bound
// alone.
func PluginFileLengthAllowed(file string) bool {
	return pluginFileInBound(file)
}

// ParsePluginFileBounded runs the length bound of the download route in front of
// parse, as pluginRequestOf does, for the external test that proves the call of
// the bound alone.
func ParsePluginFileBounded(
	ns namespace.Name, file string, parse func(namespace.Name, string) service.PluginRequest,
) service.PluginRequest {
	return boundedPluginRequest(ns, file, parse)
}

// ParsePluginFile parses the file name of the plugin download route as the
// route does, for the external test that proves its allowlists alone.
func ParsePluginFile(ns namespace.Name, file string) service.PluginRequest {
	return pluginRequestOf(ns, file)
}

// AnswerOfPluginPublish returns the answer function of a plugin publish, for the
// external test that proves its result type guard alone.
func AnswerOfPluginPublish() func(result any) (idempotency.Answer, error) {
	return pluginReleaseAnswer(identity.Object{})
}

// SendPluginRelease sends the answer of a plugin publish for result, as the
// publish handler does, for the external test that proves the entry of a failed
// answer alone.
func (h *Handler) SendPluginRelease(
	w http.ResponseWriter, r *http.Request, p identity.Principal, ns namespace.Name, result any,
) {
	a, err := h.pluginReleaseRecorded(r, p, identity.NamespaceObject(ns), result)
	if err != nil {
		h.writeError(r.Context(), w, err)

		return
	}

	idempotent.Write(w, a)
}

// FailedAnswerReason is the fixed reason of the entry of a failed answer.
const FailedAnswerReason = failedAnswerReason

// NotFoundOfPlugin returns the 404 of a plugin that is not published, for the
// external test that proves its empty name guard alone.
func NotFoundOfPlugin(req service.PluginRequest) error {
	return pluginNotFound(req)
}

// ServePluginPublish calls the plugin publish handler direct with the
// principal p and the namespace ns, as a route that lost its authentication
// step would, for the external test that proves the subject check alone.
func (h *Handler) ServePluginPublish(w http.ResponseWriter, r *http.Request, p identity.Principal, ns namespace.Name) {
	h.publishPlugin(w, r, p, identity.NamespaceObject(ns))
}

// ServePluginDownload calls the plugin download handler direct, for the same
// test.
func (h *Handler) ServePluginDownload(w http.ResponseWriter, r *http.Request, p identity.Principal, ns namespace.Name) {
	h.downloadPlugin(w, r, p, identity.NamespaceObject(ns))
}

// PluginSendable is the archive that the send step of the download takes.
type PluginSendable = pluginArchive

// SendWrappedPluginArchive resolves and opens the archive of file for p with
// the service of h, in the namespace of the path of r, passes it through wrap,
// and sends it with the send step of the download route, for the external
// tests that prove the guards of the send alone. It returns the error of the
// resolve or of the open.
func (h *Handler) SendWrappedPluginArchive(
	w http.ResponseWriter, r *http.Request, p identity.Principal, file string,
	wrap func(*service.PluginArchive) PluginSendable,
) error {
	ctx := r.Context()
	caller := callerOf(r, p)

	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return fmt.Errorf("parse the namespace: %w", err)
	}

	ref, err := h.service.ResolvePluginArchive(ctx, caller, pluginRequestOf(ns, file))
	if err != nil {
		return err
	}

	archive, err := h.service.StreamPluginArchive(ctx, caller, ref)
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := archive.Close(); closeErr != nil {
			h.logger.WarnContext(ctx, "close the plugin archive after the test send",
				slog.String("cause", "close failed"))
		}
	}()

	h.sendPluginArchive(ctx, w, wrap(archive))

	return nil
}

// ClosablePluginSendable is the archive that the send-and-close step of the
// download takes.
type ClosablePluginSendable = closablePluginArchive

// SendClosedPluginArchive resolves and opens the archive of file for p with the
// service of h, in the namespace of the path of r, passes it through wrap, and
// sends it with the send-and-close step of the download route, for the external
// tests that prove the close of the archive. The step closes the wrapped
// archive; wrap must close the archive it gets. It returns the error of the
// resolve or of the open.
func (h *Handler) SendClosedPluginArchive(
	w http.ResponseWriter, r *http.Request, p identity.Principal, file string,
	wrap func(*service.PluginArchive) ClosablePluginSendable,
) error {
	ctx := r.Context()
	caller := callerOf(r, p)

	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return fmt.Errorf("parse the namespace: %w", err)
	}

	ref, err := h.service.ResolvePluginArchive(ctx, caller, pluginRequestOf(ns, file))
	if err != nil {
		return err
	}

	archive, err := h.service.StreamPluginArchive(ctx, caller, ref)
	if err != nil {
		return err
	}

	h.sendAndClosePluginArchive(ctx, w, wrap(archive))

	return nil
}

// ErrNoPluginName and ErrResult are the causes of the two guards above.
var (
	ErrNoPluginName = errNoPluginName
	ErrResult       = errResult
)

// The causes of the guards of the page token parsers, for the external tests
// that prove each guard alone.
var (
	ErrProviderTokenLength  = errProviderTokenLength
	ErrProviderTokenDecode  = errProviderTokenDecode
	ErrProviderTokenEmpty   = errProviderTokenEmpty
	ErrProviderTokenAddress = errProviderTokenAddress
	ErrModuleTokenLength    = errModuleTokenLength
	ErrModuleTokenDecode    = errModuleTokenDecode
	ErrModuleTokenEmpty     = errModuleTokenEmpty
	ErrModuleTokenAddress   = errModuleTokenAddress
)
