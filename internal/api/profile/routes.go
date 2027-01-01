package profile

import (
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// RouteHandler serves a route after the registration wrapper has
// authenticated and authorized it.
type RouteHandler = func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object)

// Route declares one endpoint: the shared row (its ServeMux pattern, its
// scope, the actions it needs, its resolver and its handler) and the fields
// of the Idempotency-Key. Every route has the scope route.ScopeAuthorized:
// this API has no route that serves without sign-in, so its description
// marks no route public.
//
// The Actions of the row list the actions that the wrapper authorizes before
// the handler runs. A handler can need more: a read with showSecrets also
// needs profile:open, and a save that changes where secrets go also needs
// profile:open. The service checks those with the same authorizer.
type Route struct {
	route.Route[identity.Object]

	// IdempotencyKey says that the route takes the Idempotency-Key header.
	// The wrapper refuses the header on every other mutating route with
	// 400, so the server never ignores a key without an error.
	IdempotencyKey bool
	// Answer makes the answer of a route that takes the key from the result
	// of its write. It is nil for a route that does not take the key.
	Answer func(obj identity.Object) answerFunc
	// SecretAnswer is set when the answer holds a secret or a credential.
	// It returns the ID of the object that the write made, from the result
	// that Answer gets. The replay record keeps that ID in place of the
	// answer, and a replay answers 409 with the ID and no value.
	SecretAnswer func(result any) (objectID string)
	// ObjectFor, when it is set, returns the object that the wrapper
	// authorizes for the caller p, from the object that Resolve returned.
	// The read of an open session needs the caller: a session belongs to
	// the principal that opened it, and its object is its root profile.
	ObjectFor func(r *http.Request, p identity.Principal, obj identity.Object) (identity.Object, error)
	// Check, when it is set, replaces the check of Actions on one object. A
	// route on an attachment checks its actions on a profile and on another
	// object, and the body or the stored attachment names them. Check runs
	// before the handler and before the replay of a key, and it writes each
	// refusal to the audit log.
	Check func(r *http.Request, p identity.Principal, obj identity.Object) error
	// Denied, when it is set with ObjectFor, runs after the wrapper denied
	// the caller p. It gets the object that Resolve returned. A fault that it
	// returns is the answer in place of the denial.
	Denied func(r *http.Request, p identity.Principal, obj identity.Object) error
}

const (
	profilesPath  = v1Prefix + "/namespaces/{namespace}/profiles"
	profilePath   = profilesPath + "/{profile}"
	revisionsPath = profilePath + "/revisions"
	openPath      = profilePath + "/open"
	restorePath   = profilePath + "/restore"
	settingsPath  = profilePath + "/settings"
	deletedPath   = v1Prefix + "/namespaces/{namespace}/deleted-profiles"
	tagsPath      = profilePath + "/tags"
	tagPath       = tagsPath + "/{tag}"
	labelsPath    = profilePath + "/labels"
	rollbackPath  = profilePath + "/rollback"
	retractPath   = revisionsPath + "/{revision}/retract"
	diffPath      = profilePath + "/diff"
	labelKeysPath = v1Prefix + "/namespaces/{namespace}/profile-labels"
	sessionsPath  = v1Prefix + "/namespaces/{namespace}/profile-sessions"
	sessionPath   = sessionsPath + "/{session}"
	// An attachment names a profile and an object, so it is an object of the
	// namespace.
	attachmentsPath = v1Prefix + "/namespaces/{namespace}/profile-attachments"
	attachmentPath  = attachmentsPath + "/{attachment}"
	reauthorizePath = attachmentPath + "/reauthorize"
)

// buildRoutes returns the route table. It is the single source of the
// patterns that NewHandler registers and of what each pattern enforces.
func (h *Handler) buildRoutes() []Route {
	read := []identity.Action{identity.ActionProfileRead}
	write := []identity.Action{identity.ActionProfileWrite}
	manage := []identity.Action{identity.ActionProfileManage}
	open := []identity.Action{identity.ActionProfileOpen}

	// A list and a create act on the namespace. Each other route acts on one
	// profile: its object is the profile, keyed by its ID.
	return append([]Route{
		h.readRoute(profilesPath, read, h.list),
		h.keyedRoute(http.MethodPost, profilesPath, write, h.create, createdAnswer),
		h.onProfile(h.readRoute(profilePath, read, h.get)),
		h.onProfile(h.keyedRoute(http.MethodDelete, profilePath, manage, h.delete, func(identity.Object) answerFunc {
			return deletedAnswer()
		})),
		h.onProfile(h.readRoute(revisionsPath, read, h.listRevisions)),
		h.onProfile(h.keyedRoute(http.MethodPost, revisionsPath, write, h.save, func(identity.Object) answerFunc {
			return savedAnswer(http.StatusCreated)
		})),
		h.onProfile(h.readRoute(revisionsPath+"/{revision}", read, h.readRevision)),
		h.onProfile(h.readRoute(tagsPath, read, h.listTags)),
		h.onProfile(h.readRoute(tagPath, read, h.getTag)),
		h.onProfile(h.keyedRoute(http.MethodPut, tagPath, write, h.putTag, func(identity.Object) answerFunc {
			return tagAnswer()
		})),
		h.onProfile(h.keyedRoute(http.MethodDelete, tagPath, write, h.deleteTag, func(identity.Object) answerFunc {
			return deletedAnswer()
		})),
		h.onProfile(h.readRoute(labelsPath, read, h.getLabels)),
		h.onProfile(h.keyedRoute(http.MethodPatch, labelsPath, write, h.patchLabels, func(identity.Object) answerFunc {
			return labelsAnswer()
		})),
		h.readRoute(labelKeysPath, read, h.listLabelKeys),
		h.onProfile(h.keyedRoute(http.MethodPost, rollbackPath, write, h.rollback, func(identity.Object) answerFunc {
			return savedAnswer(http.StatusCreated)
		})),
		h.onProfile(h.keyedRoute(http.MethodPost, retractPath, manage, h.retract, func(identity.Object) answerFunc {
			return retractedAnswer()
		})),
		h.onProfile(h.readRoute(diffPath, read, h.diff)),
		h.onProfile(h.keyedSecretRoute(
			http.MethodPost,
			openPath,
			open,
			h.open,
			secretRouteSpec{answer: openAnswer, secret: openSecretID},
		)),
		h.readRoute(deletedPath, read, h.listDeleted),
		h.keyedRoute(http.MethodPost, restorePath, manage, h.restore, func(identity.Object) answerFunc {
			return restoredAnswer()
		}),
		h.onProfile(h.readRoute(settingsPath, read, h.readSettings)),
		h.onProfile(
			h.keyedRoute(http.MethodPatch, settingsPath, manage, h.changeSettings, func(identity.Object) answerFunc {
				return settingsAnswer()
			}),
		),
		h.onSession(h.readRoute(sessionPath, open, h.readSession)),
	}, h.attachmentRoutes()...)
}

// attachmentRoutes returns the routes of the attachments. The actions of a
// route act on the profile and on the object of the attachment, so each route
// on one attachment has its own check.
func (h *Handler) attachmentRoutes() []Route {
	read := []identity.Action{identity.ActionProfileRead}
	attach := []identity.Action{
		identity.ActionProfileAttach, identity.ActionProfileOpen, identity.ActionUnitManage,
	}
	detach := []identity.Action{identity.ActionProfileAttach, identity.ActionUnitManage}

	return []Route{
		h.readRoute(attachmentsPath, read, h.listAttachments),
		checkedBy(h.keyedRoute(http.MethodPost, attachmentsPath, attach, h.attach, func(identity.Object) answerFunc {
			return attachmentAnswer(http.StatusCreated)
		}), h.checkAttach),
		checkedBy(h.readRoute(attachmentPath, read, h.getAttachment), h.checkReadAttachment),
		checkedBy(h.keyedRoute(http.MethodDelete, attachmentPath, detach, h.detach, func(identity.Object) answerFunc {
			return deletedAnswer()
		}), h.checkDetach),
		checkedBy(
			h.keyedRoute(http.MethodPost, reauthorizePath, attach, h.reauthorize, func(identity.Object) answerFunc {
				return attachmentAnswer(http.StatusOK)
			}),
			h.checkReauthorize,
		),
	}
}

// onProfile returns rt with the resolver of a route on one profile.
func (h *Handler) onProfile(rt Route) Route {
	rt.Resolve = h.resolveProfile

	return rt
}

// checkedBy returns rt with its own check: the objects of its actions are not
// all in the path.
func checkedBy(rt Route, check func(*http.Request, identity.Principal, identity.Object) error) Route {
	rt.Check = check

	return rt
}

// onSession returns rt with the object of an open session: its root profile.
func (h *Handler) onSession(rt Route) Route {
	rt.ObjectFor = h.sessionObject
	rt.Denied = h.endDeniedSession

	return rt
}

// endDeniedSession ends the open session in the path after the wrapper denied
// its read. The service ends a session that it denies itself, but a denial of
// the wrapper never reaches the service.
func (h *Handler) endDeniedSession(r *http.Request, p identity.Principal, obj identity.Object) error {
	return h.opens.EndDeniedSession(r.Context(), actorOf(r, p), obj.Namespace(), r.PathValue("session"))
}

// readRoute makes one authorized GET row. A read does not take the
// Idempotency-Key header.
func (*Handler) readRoute(path string, actions []identity.Action, serve RouteHandler) Route {
	return Route{
		Method: http.MethodGet, Path: path, Scope: route.ScopeAuthorized, Actions: actions,
		Resolve: resolveNamespace, Serve: serve,
		IdempotencyKey: false, Answer: nil, SecretAnswer: nil, ObjectFor: nil, Check: nil, Denied: nil,
	}
}

// keyedRoute makes one authorized row that takes the Idempotency-Key header.
// answer makes the answer that the route keeps for a replay.
func (*Handler) keyedRoute(
	method, path string, actions []identity.Action, serve RouteHandler, answer func(identity.Object) answerFunc,
) Route {
	return Route{
		Method: method, Path: path, Scope: route.ScopeAuthorized, Actions: actions,
		Resolve: resolveNamespace, Serve: serve,
		IdempotencyKey: true, Answer: answer, SecretAnswer: nil, ObjectFor: nil, Check: nil, Denied: nil,
	}
}

// secretRouteSpec holds the answer and the secret ID of a keyed row whose
// answer holds a secret.
type secretRouteSpec struct {
	answer func(identity.Object) answerFunc
	secret func(result any) (objectID string)
}

// keyedSecretRoute makes one authorized row that takes the Idempotency-Key
// header and whose answer holds a secret. A replay of the key answers 409
// with the ID of the object that the first request made and no value.
func (*Handler) keyedSecretRoute(
	method, path string, actions []identity.Action, serve RouteHandler, spec secretRouteSpec,
) Route {
	return Route{
		Method: method, Path: path, Scope: route.ScopeAuthorized, Actions: actions,
		Resolve: resolveNamespace, Serve: serve,
		IdempotencyKey: true, Answer: spec.answer, SecretAnswer: spec.secret, ObjectFor: nil, Check: nil, Denied: nil,
	}
}

// Routes returns a copy of the route table.
func (h *Handler) Routes() []Route {
	out := make([]Route, len(h.routes))
	for i := range h.routes {
		out[i] = h.routes[i]
		out[i].Actions = append([]identity.Action(nil), h.routes[i].Actions...)
	}

	return out
}

// RegisteredPatterns returns a copy of every ServeMux pattern the handler
// serves, in registration order. The route test compares this with the route
// table in both directions.
func (h *Handler) RegisteredPatterns() []string {
	return h.mux.Patterns()
}

// resolveNamespace returns the namespace named in the path: the object of a
// list and of a create.
func resolveNamespace(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		return identity.Object{}, fmt.Errorf("namespace: %w", err)
	}

	return identity.NamespaceObject(name), nil
}

// resolveProfile returns the object of the profile that the path names by
// its name or its prf- ID: profile/<namespace>/<prf-ID>, so a grant on the
// profile follows a rename. A profile that does not exist, and a segment
// that is not a name or an ID, resolve to the namespace: a caller with no
// access gets the same refusal whether the profile exists or not, and the
// handler answers the bad name or the missing profile after the check.
func (h *Handler) resolveProfile(w http.ResponseWriter, r *http.Request) (identity.Object, error) {
	nsObj, err := resolveNamespace(w, r)
	if err != nil {
		return identity.Object{}, err
	}

	ref, ok := pathRef(r)
	if !ok {
		return nsObj, nil
	}

	return h.profiles.Object(r.Context(), nsObj.Namespace(), ref)
}

// pathRef reads the profile segment of the path, and false when it is not a
// profile name or a profile ID.
func pathRef(r *http.Request) (profile.Ref, bool) {
	ref, err := profile.ParseRef(r.PathValue("profile"))

	return ref, err == nil
}

// sessionObject returns the object of the open session in the path for the
// caller p: its root profile, or the namespace when p has no such session.
func (h *Handler) sessionObject(r *http.Request, p identity.Principal, obj identity.Object) (identity.Object, error) {
	return h.profiles.SessionObject(r.Context(), p, obj.Namespace(), r.PathValue("session"))
}

// kit returns the route steps that this API shares with the other
// tool-neutral APIs.
func (h *Handler) kit() route.Guard {
	return route.Guard{Tokens: h.authn, Sessions: h.sessions, Refusals: h.guard, Addresses: h.addresses}
}

// enforce wraps one route table row in the shared wrapper: it
// authenticates, resolves the object, authorizes every declared action on it,
// and only then runs the handler. A mutating request with the
// Idempotency-Key header goes to the keyed path after the same checks, so a
// caller who lost the action gets 403 and never the stored answer.
func (h *Handler) enforce(rt Route) http.HandlerFunc {
	steps := route.StepsOf(h.kit(), rt.Route, route.Self)

	if rt.Check != nil {
		steps.Authorize = rt.Check
	}

	if rt.ObjectFor != nil {
		steps.Authorize = func(r *http.Request, p identity.Principal, obj identity.Object) error {
			return h.authorizeFor(r, rt, p, obj)
		}
	}

	steps.Serve = func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		if route.Mutating(r) && idempotent.Present(r) {
			h.serveKeyed(w, r, rt, p, obj)

			return
		}

		rt.Serve(w, r, p, obj)
	}

	return route.Enforce(h.kit(), h.writeError, steps)
}

// authorizeFor authorizes each action of rt on the object that rt.ObjectFor returns
// for the caller p, and runs rt.Denied after a denial. A fault of rt.Denied is then
// the answer: a denial that no audit log holds must not look like a normal one.
func (h *Handler) authorizeFor(r *http.Request, rt Route, p identity.Principal, obj identity.Object) error {
	target, err := rt.ObjectFor(r, p, obj)
	if err != nil {
		return err
	}

	err = h.kit().AuthorizeAll(r, p, target, rt.Actions)
	if rt.Denied == nil || !errors.Is(err, identity.ErrDenied) {
		return err
	}

	if fault := rt.Denied(r, p, obj); fault != nil {
		return fault
	}

	return err
}

// serveKeyed serves a mutating request that has the Idempotency-Key header.
// The caller has authorized it: a replay never skips the check of the action.
func (h *Handler) serveKeyed(
	w http.ResponseWriter, r *http.Request, rt Route, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	if !rt.IdempotencyKey || h.idem == nil {
		h.writeError(ctx, w, errIdempotencyKey)

		return
	}

	// ProfileID is empty for the namespace, the object of a create, and of a name that no
	// profile has now.
	err := h.idem.HandleObject(w, r, obj.ProfileID(), idempotent.Call{
		Principal:    p.Subject,
		Build:        rt.Answer(obj),
		SecretAnswer: rt.SecretAnswer,
		Required:     false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			// A replay of a delete can succeed after the profile is gone. A fresh
			// write must never follow a name that appeared during the lookup.
			if _, valid := pathRef(r); valid && rt.Path != restorePath && !obj.IsProfile() {
				h.writeError(r.Context(), w, profile.ErrNotFound)

				return
			}

			rt.Serve(w, r, p, obj)
		},
	})
	if err != nil {
		h.writeError(ctx, w, err)
	}
}

// errIdempotencyKey is the answer to a key on a route that does not take it.
var errIdempotencyKey = problem.BadRequest(
	errcode.RequestIdempotencyKeyUnsupported,
	"this route does not take the Idempotency-Key header: send the request without it",
)
