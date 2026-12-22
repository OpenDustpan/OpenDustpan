package registry

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Wire shapes of the plugin routes.
//
// Contract: never remove or rename these fields.
type publishPluginBody struct {
	Files []publishFile `json:"files"`
}

type pluginReleaseFile struct {
	Role     string `json:"role"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Platform string `json:"platform,omitempty"`
	Size     int64  `json:"size,omitempty"`
}

type pluginReleaseDocument struct {
	Namespace      string              `json:"namespace"`
	Name           string              `json:"name"`
	Version        string              `json:"version"`
	PublishedAt    string              `json:"publishedAt"`
	PublishedBy    string              `json:"publishedBy"`
	KeyFingerprint string              `json:"keyFingerprint"`
	Files          []pluginReleaseFile `json:"files"`
}

func toPluginRelease(r registry.Release) pluginReleaseDocument {
	files := make([]pluginReleaseFile, 0, fixedFiles+len(r.Archives))
	files = append(
		files,
		pluginReleaseFile{
			Role:     string(service.RoleSums),
			Name:     r.SumsFile,
			SHA256:   r.SumsSHA256,
			Platform: "",
			Size:     0,
		},
		pluginReleaseFile{
			Role: string(
				service.RoleSignature,
			),
			Name:     r.SignatureFile,
			SHA256:   r.SignatureSHA256,
			Platform: "",
			Size:     0,
		},
	)

	for i := range r.Archives {
		a := &r.Archives[i]
		files = append(files, pluginReleaseFile{
			Role: string(service.RoleArchive), Name: a.FileName, SHA256: a.SHA256, Platform: a.Platform, Size: a.Size,
		})
	}

	return pluginReleaseDocument{
		Namespace: r.Address.Namespace.String(),
		Name:      r.Address.Name,
		Version:   r.Version,
		PublishedAt: formatTime(
			r.PublishedAt,
		),
		PublishedBy:    r.PublishedBy,
		KeyFingerprint: r.KeyFingerprint,
		Files:          files,
	}
}

// pluginReleaseAnswer answers a plugin publish: 200 with the release. A repeat
// of a published version answers 200 too.
func pluginReleaseAnswer(identity.Object) answerFunc {
	return func(result any) (idempotency.Answer, error) {
		rel, ok := result.(registry.Release)
		if !ok {
			// Defense in depth: the service returns a registry.Release, and the route
			// checks the publish action before it calls the service. This branch stays
			// so that a result of another type fails closed and never reaches the
			// document. It does not rely on the service or on the route.
			return idempotency.Answer{}, errResult
		}

		return jsonAnswer(http.StatusOK, toPluginRelease(rel))
	}
}

// publishPlugin serves PUT .../registry/plugins/{name}/versions/{version}.
func (h *Handler) publishPlugin(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	// Defense in depth: the route authenticates the request before the handler
	// runs. This check stays so that a route that lost its check cannot call the
	// service with no subject. It does not rely on the route or on the service.
	if p.Subject == "" {
		h.writePluginError(ctx, w, r, identity.ActionRegistryPublish, identity.ErrUnauthenticated)

		return
	}

	var body publishPluginBody
	if err := readBody(w, r, &body); err != nil {
		// The refusal of the body writes its denied entry before the answer. The
		// entry has a fixed reason and no text of the body.
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: identity.ActionRegistryPublish, Object: obj, Reason: malformedPublishReason,
			ReasonWithin: nil, Window: 0,
		})
		h.writeError(ctx, w, err)

		return
	}

	req := service.PluginPublishRequest{
		Namespace: obj.Namespace(), Name: r.PathValue("name"), Version: r.PathValue("version"),
		Files: make([]service.StagedFile, 0, len(body.Files)),
	}

	for i := range body.Files {
		f := &body.Files[i]
		req.Files = append(req.Files, service.StagedFile{Role: service.FileRole(f.Role), Name: f.Name, Token: f.Upload})
	}

	rel, err := h.service.PublishPlugin(ctx, callerOf(r, p), req)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	a, err := h.pluginReleaseRecorded(r, p, obj, rel)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	idempotent.Write(w, a)
}

// pluginReleaseRecorded makes the answer of a plugin publish for result. When
// the answer cannot be made, it records a failure entry of the publish with the
// fixed reason failedAnswerReason before the caller answers the error, so the
// audit log does not show only the success entry of the service for a request
// that got an error. The outcome is a failure and not a denial: the service
// stored the release and wrote its success entry before this step. The entry
// holds no text of the result.
func (h *Handler) pluginReleaseRecorded(
	r *http.Request, p identity.Principal, obj identity.Object, result any,
) (idempotency.Answer, error) {
	a, err := pluginReleaseAnswer(obj)(result)
	if err != nil {
		h.service.RecordPluginAnswerFailure(r.Context(), callerOf(r, p), obj.Namespace())

		return idempotency.Answer{}, err
	}

	return a, nil
}

const (
	// pluginFilePrefix and pluginFileSuffix frame the file name that the Pulumi
	// CLI asks for: pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz.
	pluginFilePrefix = "pulumi-resource-"
	pluginFileSuffix = ".tar.gz"
	// pluginSendLimit bounds the time to send one archive, so a client that reads
	// no byte cannot hold a connection and a spool file for ever.
	pluginSendLimit = 30 * time.Minute
	// maxPlatformPart is the longest operating system or architecture name.
	maxPlatformPart = 32
	// maxPluginFileBytes is the longest file name of the download route. A name
	// and a version are at most 64 bytes each, so a longer text is no archive name.
	maxPluginFileBytes = 255
	// platformParts is the number of dash-separated parts of "<os>-<arch>".
	platformParts = 2
	// anonymousSubject is the subject of the audit entry of a request with no
	// valid access token. It has no scheme prefix, so it names no real subject.
	anonymousSubject = "anonymous"
)

// platformPartRE is an operating system or an architecture of a plugin archive.
var platformPartRE = regexp.MustCompile(`^[a-z0-9]+$`)

// pluginRequestOf reads the name of an archive that the Pulumi CLI asks for.
// The text comes from outside the process. It must be exactly
// pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz with a registry-safe
// name, a version and an operating system and architecture in the allowlist
// form. The leftmost split that gives a valid name and a valid version wins: a
// name has no dot and a version always has two, so only one split is valid.
//
// A text that fails gives a request with no name. The service refuses that
// request and writes its audit entry, and the route answers with errNoPluginName,
// so the text never reaches a store or an answer.
//
// Defense in depth: the service checks the request again and the store reads
// by address only. This boundary check stays so that no text outside the
// allowlist reaches the service. It does not rely on those layers.
func pluginRequestOf(ns namespace.Name, file string) service.PluginRequest {
	return boundedPluginRequest(ns, file, splitPluginFile)
}

// boundedPluginRequest runs parse on the file name only when the name is within
// the length bound. A name over the bound gives a request with no name, and
// parse does not run.
func boundedPluginRequest(
	ns namespace.Name, file string, parse func(namespace.Name, string) service.PluginRequest,
) service.PluginRequest {
	if !pluginFileInBound(file) {
		return service.PluginRequest{Namespace: ns, Name: "", Version: "", OS: "", Arch: ""}
	}

	return parse(ns, file)
}

// splitPluginFile reads the parts of an archive name with the allowlists of
// pluginRequestOf. It does not check the length bound.
func splitPluginFile(ns namespace.Name, file string) service.PluginRequest {
	none := service.PluginRequest{Namespace: ns, Name: "", Version: "", OS: "", Arch: ""}

	body, ok := strings.CutPrefix(file, pluginFilePrefix)
	if !ok {
		return none
	}

	body, ok = strings.CutSuffix(body, pluginFileSuffix)
	if !ok {
		return none
	}

	// The last two dash-separated parts are the operating system and the
	// architecture; the parts before them hold the name and the version.
	parts := strings.Split(body, "-")
	if len(parts) <= platformParts {
		return none
	}

	head := len(parts) - platformParts
	rest, osName, arch := strings.Join(parts[:head], "-"), parts[head], parts[head+1]

	if !validPlatformPart(osName) || !validPlatformPart(arch) {
		return none
	}

	for i := 0; i+2 <= len(rest); i++ {
		if !strings.HasPrefix(rest[i:], "-v") {
			continue
		}

		name, version := rest[:i], rest[i+2:]

		addr := registry.Address{Namespace: ns, Kind: registry.KindPlugin, Name: name, System: ""}
		if addr.Validate() == nil && registry.ValidateVersion(version) == nil {
			return service.PluginRequest{Namespace: ns, Name: name, Version: version, OS: osName, Arch: arch}
		}
	}

	return none
}

// pluginFileInBound reports whether the file name is at most maxPluginFileBytes
// long. The longest valid archive name is shorter, so the bound does not change
// which names pluginRequestOf accepts. It stops the parse of a long text before
// the split and the loop.
//
// Defense in depth: the allowlist checks after this bound refuse a long text
// too; this bound stays so that the parse cost has a limit that does not rely
// on those checks.
func pluginFileInBound(file string) bool {
	return len(file) <= maxPluginFileBytes
}

func validPlatformPart(s string) bool {
	return len(s) <= maxPlatformPart && platformPartRE.MatchString(s)
}

// errNoPluginName is the answer for an archive name that is not valid. It holds
// no byte of the name.
var errNoPluginName = problem.Fixed(
	http.StatusNotFound, errcode.RegistryNotFound,
	"no plugin archive has this name: ask for pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz",
)

// pluginNotFound returns the 404 for a plugin that is not published. It names
// the plugin, the version, the operating system and the architecture, which the
// caller sent and which passed the allowlist, and the publish call that fixes
// it. It is the same answer for an unknown plugin and for a plugin of another
// namespace.
func pluginNotFound(req service.PluginRequest) error {
	if req.Name == "" {
		// Defense in depth: pluginRequestOf and the service check refuse a request
		// with no name before any not-found answer. This branch stays so that an
		// empty name never reaches the text below. It does not rely on the parser or
		// on the service check.
		return errNoPluginName
	}

	return problem.Fixed(http.StatusNotFound, errcode.RegistryNotFound, fmt.Sprintf(
		"plugin %s version %s for %s-%s is not published in this namespace: publish it with PUT %s",
		req.Name, req.Version, req.OS, req.Arch, pluginPublishTarget(req),
	))
}

// pluginCorrupt returns the 403 for a stored archive that fails its checksum.
func pluginCorrupt(req service.PluginRequest) error {
	return problem.Fixed(http.StatusForbidden, errcode.RegistryArchiveCorrupt, fmt.Sprintf(
		"stored archive fails its checksum: plugin %s version %s for %s-%s: publish a new version of the plugin with PUT %s",
		req.Name,
		req.Version,
		req.OS,
		req.Arch,
		pluginPublishTargetFor(req, "<new version>"),
	))
}

// pluginSpoolsRetryAfter is the wait of the 503 of a download over the spool
// bound: the wait of the 503 of a full body budget (bodygate.RetryAfterSeconds).
const pluginSpoolsRetryAfter = time.Second

// pluginSpoolsBusy returns the 503 for a download that the service refused
// because all download spools of the server are in use. The status is 503 and
// not 429: the bound is the capacity of the server, not a rate of one caller.
// The answer names the setting and the wait in Retry-After.
func pluginSpoolsBusy() error {
	p := problem.New(http.StatusServiceUnavailable, errcode.RegistrySpoolsBusy, registry.ErrSpoolsBusy.Error(),
		errcode.Quantity("retryAfterSeconds", problem.RetryAfterSeconds(pluginSpoolsRetryAfter)))
	p.RetryAfter = pluginSpoolsRetryAfter

	return &problem.Error{Problem: p}
}

// pluginPublishTarget returns the path of the publish call of a plugin version.
func pluginPublishTarget(req service.PluginRequest) string {
	return pluginPublishTargetFor(req, req.Version)
}

// pluginPublishTargetFor returns the path of the publish call of a version of
// the plugin of req.
func pluginPublishTargetFor(req service.PluginRequest, version string) string {
	return v1Prefix + "/namespaces/" + req.Namespace.String() + "/registry/plugins/" + req.Name + "/versions/" +
		version
}

// errPluginUnauthenticated is the 401 of a download with no valid access token.
var errPluginUnauthenticated = problem.Fixed(
	http.StatusUnauthorized, errcode.AuthUnauthenticated,
	"send a valid access token to download a plugin: run opendustpan status to check your token",
)

// enforcePluginDownload wraps the download route. It runs the same steps as
// enforce, with two differences that the route table marks with
// NotFoundOnDeniedRead: a caller that the authorizer refuses for the read
// answers 404, as an unknown plugin does, so the answer does not tell whether
// the plugin exists, and a request with no valid token writes an audit entry
// before it answers 401.
func (h *Handler) enforcePluginDownload(rt Route) http.HandlerFunc {
	steps := route.StepsOf(h.kit(), rt.Route, route.Self)
	steps.Authorize = func(r *http.Request, p identity.Principal, obj identity.Object) error {
		return h.authorizePluginRead(r, p, obj, rt.Actions)
	}

	return h.enforcePluginRoute(steps, identity.ActionRegistryRead)
}

// enforcePluginRoute returns the handler of a plugin route with the steps of
// the route. The error writer of each request holds that request, so the 401 of
// a request with no valid token always writes its audit entry for action.
func (h *Handler) enforcePluginRoute(steps route.Steps[identity.Object], action identity.Action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		write := func(ctx context.Context, w http.ResponseWriter, err error) {
			h.writePluginError(ctx, w, r, action, err)
		}

		route.Enforce(h.kit(), write, steps)(w, r)
	}
}

// authorizePluginRead authorizes the read actions of the route. The recorder
// writes the audit entry of a refusal. A refusal by the policy answers
// registry.ErrNotFound alone: a wrap that also holds the denial would answer 403.
func (h *Handler) authorizePluginRead(
	r *http.Request, p identity.Principal, obj identity.Object, actions []identity.Action,
) error {
	err := h.kit().AuthorizeAll(r, p, obj, actions)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		return err
	case errors.Is(err, identity.ErrDenied):
		return registry.ErrNotFound
	default:
		return err
	}
}

// writePluginError answers an error of a plugin route for action (the registry
// read action of the download, the registry publish action of the publish). A
// request with no valid token gets its audit entry and a 401; the 401 of a
// download names the command that helps. The request is an argument, so no
// path can answer 401 without the entry. Every other error goes to the writer
// of the API.
func (h *Handler) writePluginError(
	ctx context.Context, w http.ResponseWriter, r *http.Request, action identity.Action, err error,
) {
	if !errors.Is(err, identity.ErrUnauthenticated) {
		h.writeError(ctx, w, err)

		return
	}

	h.recordUnauthenticatedPlugin(ctx, r, action)

	if action == identity.ActionRegistryRead {
		h.writeError(ctx, w, errPluginUnauthenticated)

		return
	}

	h.writeError(ctx, w, err)
}

// recordUnauthenticatedPlugin writes the audit entry of a plugin request for
// action that has no valid token. The recorder cleans and cuts the text of the
// request, applies its limiter, and writes in the installation scope. An
// anonymous caller lacks every action, so it never writes into the audit log
// of a namespace, and the entry is the same for an existing and a missing
// namespace. The entry holds the reason and the route, never the credential.
func (h *Handler) recordUnauthenticatedPlugin(ctx context.Context, r *http.Request, action identity.Action) {
	obj := identity.ServerObject()

	reason := unauthenticatedDownloadReason
	if action != identity.ActionRegistryRead {
		reason = unauthenticatedPublishReason
	}

	var guest identity.Principal

	guest.Subject = anonymousSubject

	// Every anonymous caller has the one subject, so the limiter keys the entry
	// by the client address. One client cannot hide the refusal of another.
	h.guard.RecordKeyed(ctx, r, guest, refusal.Denial{
		Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: "", ByClient: true})
}

// The fixed reasons of the audit entry of a plugin request with no valid token.
const (
	unauthenticatedDownloadReason = "plugin download without a valid access token"
	unauthenticatedPublishReason  = "plugin publish without a valid access token"
	// malformedPublishReason is the fixed reason of a plugin publish whose
	// body cannot be read or decoded.
	malformedPublishReason = "plugin publish with a body that is not valid"
	// failedAnswerReason is the fixed reason of a plugin publish whose answer
	// cannot be made from the result of the service.
	failedAnswerReason = service.ReasonPluginAnswerFailed
)

// downloadPlugin serves GET .../registry/plugins/{file}: the stored archive of
// one plugin version for one platform. The service checks the blob against the
// stored SHA-256 before it returns, so no byte leaves the server before the
// check.
func (h *Handler) downloadPlugin(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	// Defense in depth: the route authenticates the request before the handler
	// runs. This check stays so that a route that lost its check cannot call the
	// service with no subject. It does not rely on the route or on the service.
	if p.Subject == "" {
		h.writePluginError(ctx, w, r, identity.ActionRegistryRead, identity.ErrUnauthenticated)

		return
	}

	caller := callerOf(r, p)
	req := pluginRequestOf(obj.Namespace(), r.PathValue("file"))

	ref, err := h.service.ResolvePluginArchive(ctx, caller, req)
	if err != nil {
		h.writePluginRefusal(ctx, w, req, err)

		return
	}

	archive, err := h.service.StreamPluginArchive(ctx, caller, ref)
	if err != nil {
		h.writePluginRefusal(ctx, w, req, err)

		return
	}

	h.sendAndClosePluginArchive(ctx, w, archive)
}

// pluginArchive is the checked archive that sendPluginArchive sends.
// *service.PluginArchive satisfies it.
type pluginArchive interface {
	io.Reader
	SHA256() string
	Size() int64
	Finish(ctx context.Context, sendErr error)
}

// closablePluginArchive is a checked archive whose Close removes its spool
// file. *service.PluginArchive satisfies it.
type closablePluginArchive interface {
	pluginArchive
	io.Closer
}

// sendAndClosePluginArchive sends the checked archive and closes it whatever
// the result: a whole send, a refused send or an aborted send.
func (h *Handler) sendAndClosePluginArchive(ctx context.Context, w http.ResponseWriter, archive closablePluginArchive) {
	defer func() {
		// The spool file goes away whatever the result. A failed close leaves
		// nothing to answer: the bytes are sent or the connection is aborted.
		if closeErr := archive.Close(); closeErr != nil {
			h.logger.WarnContext(ctx, "close the plugin archive after the send", slog.String("cause", "close failed"))
		}
	}()

	h.sendPluginArchive(ctx, w, archive)
}

// sendPluginArchive sends the checked archive. Each failure records the failed
// send through Finish, so the audit log shows that the archive did not arrive
// whole. A failure after the status line aborts the connection.
func (h *Handler) sendPluginArchive(ctx context.Context, w http.ResponseWriter, archive pluginArchive) {
	// A client that reads no byte holds the connection for at most this long.
	// Fail closed: a writer that cannot set the deadline gets no byte, because a
	// send with no deadline lets a slow client hold the spool and the connection
	// with no time limit. The failed send is recorded through Finish.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(pluginSendLimit)); err != nil {
		// The cause is a fixed text: the error of the connection can hold an address.
		h.logger.WarnContext(ctx, "plugin send refused: the write deadline cannot be set",
			slog.String("cause", "set write deadline failed"))
		archive.Finish(ctx, err)
		h.writeError(ctx, w, fmt.Errorf("set the write deadline: %w", err))

		return
	}

	// Fail closed: the service gives the digest that it computed, so it is hex.
	// A digest that does not decode sends no byte and records the failed send.
	sum, decodeErr := hex.DecodeString(archive.SHA256())
	if decodeErr != nil {
		archive.Finish(ctx, decodeErr)
		h.writeError(ctx, w, fmt.Errorf("decode the archive SHA-256: %w", decodeErr))

		return
	}

	header := w.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Length", strconv.FormatInt(archive.Size(), 10))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Digest", "sha-256="+base64.StdEncoding.EncodeToString(sum))
	// The fallbacks of the plugin docs compare the archive with this value
	// before the Pulumi CLI installs it.
	header.Set(archiveSHA256Header, archive.SHA256())
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	// Fail closed: a read that ends before the stored size is a send that is not
	// whole, also when the reader reports no error.
	written, copyErr := io.Copy(w, archive)
	if copyErr == nil && written != archive.Size() {
		copyErr = io.ErrShortWrite
	}

	if copyErr != nil {
		archive.Finish(ctx, copyErr)

		// The status line has left. Ending the transfer by force is the one way
		// to tell the client that the archive is not whole.
		panic(http.ErrAbortHandler)
	}
}

// writePluginRefusal answers the refusal of the service for a plugin request.
func (h *Handler) writePluginRefusal(ctx context.Context, w http.ResponseWriter, req service.PluginRequest, err error) {
	switch {
	case errors.Is(err, service.ErrIntegrity):
		h.writeError(ctx, w, pluginCorrupt(req))
	case errors.Is(err, registry.ErrNotFound):
		h.writeError(ctx, w, pluginNotFound(req))
	case errors.Is(err, registry.ErrSpoolsBusy):
		h.writeError(ctx, w, pluginSpoolsBusy())
	default:
		h.writeError(ctx, w, err)
	}
}
