package server

// The settings resource of the installation and of a namespace. Each scope
// has one resource: GET answers each declared setting with its effective
// value and its source, and PATCH changes database values with a JSON merge
// patch. The resource has one revision, which is its ETag. A PATCH needs
// If-Match.
//
//   - server:read-settings and server:manage-settings act on @server,
//   - namespace:read-settings and namespace:manage-settings act on the
//     namespace.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// The paths of the settings resources.
const (
	settingsPath          = "/api/dustpan/v1/settings"
	namespaceSettingsPath = "/api/dustpan/v1/namespaces/{namespace}/settings"
)

// settingValue is the value of a setting on the wire: a string, a boolean, a
// whole number or null. The kind of the setting says which.
type settingValue any

// settingBody is one setting on the wire. value, default and databaseValue
// are a string, a boolean or a whole number, as kind says, or null. A secret
// has null in all three and says in set whether the static layer gave it a
// value.
//
// Contract: never remove or rename these fields. The console reads only this
// API, and it updates on its own schedule.
type settingBody struct {
	Key             string       `json:"key"`
	Scope           string       `json:"scope"`
	Kind            string       `json:"kind"`
	Value           settingValue `json:"value"`
	Default         settingValue `json:"default"`
	Source          string       `json:"source"`
	Locked          bool         `json:"locked"`
	LockedBy        string       `json:"lockedBy"`
	Shadowed        bool         `json:"shadowed"`
	DatabaseValue   settingValue `json:"databaseValue"`
	Ignored         string       `json:"ignoredReason"`
	Apply           string       `json:"apply"`
	Secret          bool         `json:"secret"`
	Set             bool         `json:"set"`
	DatabaseLayer   bool         `json:"databaseLayer"`
	ReducesSecurity bool         `json:"mayReduceSecurity"`
	Description     string       `json:"description"`
}

// settingsPatchRequest is the body of a change on the wire: a JSON merge patch
// with one member for each setting. A value sets the database value of the
// setting, and null deletes it.
type settingsPatchRequest map[string]settingValue

// settingsBody is the resource of one scope on the wire.
type settingsBody struct {
	Revision int64         `json:"revision"`
	Settings []settingBody `json:"settings"`
}

// settingValueSchema declares the schema of the value of a setting, which the
// kind of the setting selects.
//
//nolint:gochecknoglobals // A fixed value; Go has no constant structs.
var settingValueSchema = apidesc.Declare[settingValue](map[string]any{
	"description": "A string, a boolean or a whole number, as the kind of the setting says. It is null for a " +
		"secret, and for a database value that does not exist.",
})

// The errors of the settings routes that no domain sentinel carries.
var (
	errSettingsUnavailable = &codedError{
		status: http.StatusNotImplemented, code: errcode.SettingsUnavailable, args: nil,
		message: "the store of this server keeps no settings",
	}
	errSettingsMediaType = &codedError{
		status: http.StatusUnsupportedMediaType, code: errcode.RequestContentTypeUnsupported, args: nil,
		message: "content type must be " + mergePatchType,
	}
	errSettingsTooLarge = &codedError{
		status: http.StatusRequestEntityTooLarge, code: errcode.RequestBodyTooLarge,
		args:    []errcode.Value{errcode.Quantity("maxBytes", setting.MaxBodyBytes)},
		message: "the body is larger than the limit of the settings",
	}
	errSettingsBody = &codedError{
		status: http.StatusBadRequest, code: errcode.SettingsPatchInvalid, args: nil,
		message: "the body must be one JSON object of settings, with a string, a boolean, a whole number " +
			"or null for each value",
	}
	errSettingsIfMatchRequired = &codedError{
		status: http.StatusPreconditionRequired, code: errcode.RequestPreconditionRequired, args: nil,
		message: `send If-Match with the ETag of the last read, for example "3"`,
	}
	errSettingsIfMatchInvalid = &codedError{
		status: http.StatusBadRequest, code: errcode.RequestIfMatchInvalid, args: nil,
		message: `If-Match must be one revision in quotes, as the ETag of a read gives it, for example "3"`,
	}
	errSettingsChanged = &codedError{
		status: http.StatusPreconditionFailed, code: errcode.SettingsRevisionStale, args: nil,
		message: "the settings changed since the revision of If-Match: read them again with GET " + settingsPath,
	}
)

// settingsError maps an error of the settings service to a coded error. An
// error that it does not know passes through, so the other classifiers answer
// it: a namespace that does not exist answers 404, a store in maintenance
// mode answers 503, and anything else answers a plain 500.
func settingsError(err error) error {
	keyErr, hasKey := errors.AsType[*setting.KeyError](err)

	if invalid := invalidListError(err, keyErr); invalid != nil {
		return invalid
	}

	switch {
	case errors.Is(err, setting.ErrLocked) && hasKey:
		return &codedError{
			status: http.StatusConflict, code: errcode.SettingsLocked,
			args: []errcode.Value{
				errcode.Identifier("key", keyErr.Key), errcode.Identifier("source", string(keyErr.Source)),
			},
			message: "the setting " + keyErr.Key + " is set by " + keyErr.By + ": change it there, or send null " +
				"to delete the database value that it hides",
		}
	case errors.Is(err, setting.ErrStaticOnly) && hasKey:
		return &codedError{
			status:  http.StatusConflict,
			code:    errcode.SettingsStaticOnly,
			args:    []errcode.Value{errcode.Identifier("key", keyErr.Key)},
			message: "the setting " + keyErr.Key + " has no database layer: only a flag, a variable or the file sets it",
		}
	case errors.Is(err, setting.ErrInvalidValue) && hasKey:
		return &codedError{
			status: http.StatusBadRequest, code: errcode.SettingsValueInvalid,
			args:    []errcode.Value{errcode.Identifier("key", keyErr.Key)},
			message: "the value of " + keyErr.Key + " is not valid: " + keyErr.Reason,
		}
	case errors.Is(err, setting.ErrUnknownKey):
		return &codedError{
			status: http.StatusBadRequest, code: errcode.SettingsKeyUnknown, args: nil,
			message: "the body names a setting that this scope does not declare",
		}
	case errors.Is(err, setting.ErrInvalidPatch):
		return errSettingsBody
	case errors.Is(err, setting.ErrPreconditionFailed):
		return errSettingsChanged
	default:
		return err
	}
}

// invalidListError maps a bad IP allowlist to 400 ip-allowlist.invalid-cidr,
// with the reason that names the bad entry. It answers nil for any other
// error. The settings service keeps only the text of the check of a value,
// so a bad installation list arrives as an invalid value of its key, and
// keyErr holds the reason. A nil err answers nil.
func invalidListError(err error, keyErr *setting.KeyError) error {
	var reason string

	switch {
	case keyErr != nil && isListKey(keyErr.Key) && errors.Is(err, setting.ErrInvalidValue):
		reason = keyErr.Reason
	case errors.Is(err, ipallow.ErrInvalidList):
		reason = err.Error()
	default:
		return nil
	}

	return &codedError{
		status: http.StatusBadRequest, code: errcode.IPAllowlistInvalidCIDR, args: nil,
		message: "the IP allowlist is not valid: " + reason,
	}
}

// isListKey reports whether key holds an IP allowlist.
func isListKey(key string) bool {
	return key == ipallow.SettingInstallation || key == ipallow.SettingNamespace
}

// settingsOf converts a resource to its wire form.
func settingsOf(res setting.Resource) settingsBody {
	out := settingsBody{Revision: res.Revision, Settings: make([]settingBody, 0, len(res.Items))}

	for i := range res.Items {
		out.Settings = append(out.Settings, settingOf(&res.Items[i]))
	}

	return out
}

// settingOf converts one item to its wire form.
func settingOf(item *setting.Item) settingBody {
	body := settingBody{
		Key: item.Key, Scope: string(item.Level), Kind: string(item.Kind), Value: nil, Default: nil,
		Source: string(item.Source), Locked: item.Locked, LockedBy: item.LockedBy, Shadowed: item.Shadowed,
		DatabaseValue: nil, Ignored: item.Ignored, Apply: string(item.Apply), Secret: item.Secret, Set: item.Set,
		DatabaseLayer: item.Database, ReducesSecurity: item.ReducesSecurity, Description: item.Doc,
	}

	if item.Secret {
		return body
	}

	body.Value = typedValue(item.Kind, item.Value)
	body.Default = typedValue(item.Kind, item.Default)

	if item.HasDatabaseValue {
		body.DatabaseValue = typedValue(item.Kind, item.DatabaseValue)
	}

	return body
}

// typedValue converts the text form of a value to its JSON form.
func typedValue(kind setting.Kind, text string) any {
	switch kind {
	case setting.KindBool:
		return text == "true"
	case setting.KindInt:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil
		}

		return n
	case setting.KindString:
		return text
	default:
		return nil
	}
}

// settingsETag returns the ETag of a revision.
func settingsETag(revision int64) string {
	return `"` + strconv.FormatInt(revision, 10) + `"`
}

// settingsIfMatch returns the revision of the If-Match header. The header
// holds one revision in quotes, as the ETag of a read gives it. A change needs
// it: a missing header answers 428, and any other form answers 400. A weak
// tag never matches, so it answers 412 as a revision that changed.
func settingsIfMatch(r *http.Request) (int64, error) {
	values := apidesc.HeaderValues(r, "If-Match")
	if len(values) == 0 {
		return 0, errSettingsIfMatchRequired
	}

	if len(values) > 1 {
		return 0, errSettingsIfMatchInvalid
	}

	raw := strings.TrimSpace(values[0])

	if weak, ok := strings.CutPrefix(raw, "W/"); ok {
		if _, err := quotedRevision(weak); err != nil {
			return 0, err
		}

		return 0, errSettingsChanged
	}

	return quotedRevision(raw)
}

// quotedRevision accepts only a tag a read can emit. ParseInt alone
// also accepts signs and leading zeros, which change the tag.
func quotedRevision(s string) (int64, error) {
	if len(s) < 3 || s[0] != '"' || s[len(s)-1] != '"' {
		return 0, errSettingsIfMatchInvalid
	}

	v, err := strconv.ParseInt(s[1:len(s)-1], 10, 64)
	if err != nil || v < 0 || settingsETag(v) != s {
		return 0, errSettingsIfMatchInvalid
	}

	return v, nil
}

// settingsRoutes returns the rows of the settings resources. Nil service
// means the store keeps no settings: the routes answer 501.
func (h *Handler) settingsRoutes() []Route {
	return []Route{
		{
			Method: http.MethodGet,
			Path:   settingsPath,
			Scope:  ScopeAuthorized,
			Actions: []identity.Action{
				identity.ActionServerReadSettings,
			},
			Resolve:      resolveServer,
			ActionsFor:   nil,
			OpaqueDenial: false,
			Serve:        h.getSettings,
		},
		{
			Method: http.MethodPatch,
			Path:   settingsPath,
			Scope:  ScopeAuthorized,
			Actions: []identity.Action{
				identity.ActionServerManageSettings,
			},
			Resolve:      resolveServer,
			ActionsFor:   nil,
			OpaqueDenial: false,
			Serve:        h.patchSettings,
		},
		{
			Method: http.MethodGet, Path: namespaceSettingsPath, Scope: ScopeAuthorized,
			Actions: []identity.Action{identity.ActionNamespaceReadSettings}, Resolve: resolveNamespacePath,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.getSettings,
		},
		{
			Method: http.MethodPatch, Path: namespaceSettingsPath, Scope: ScopeAuthorized,
			Actions: []identity.Action{identity.ActionNamespaceManageSettings}, Resolve: resolveNamespacePath,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.patchSettings,
		},
	}
}

// settingScope returns the scope of the settings resource that obj names.
func settingScope(obj identity.Object) setting.Scope {
	if obj.Namespace() == "" {
		return setting.InstallationScope()
	}

	return setting.NamespaceScope(obj.Namespace())
}

// manageAction returns the action that changes the settings of obj.
func manageAction(obj identity.Object) identity.Action {
	if obj.Namespace() == "" {
		return identity.ActionServerManageSettings
	}

	return identity.ActionNamespaceManageSettings
}

// getSettings serves GET /api/dustpan/v1/settings and the namespace form. It
// answers 200 with each declared setting of the scope and the revision, which
// is also the ETag. The answer of the installation also holds the limits for
// callers who have not signed in. They are not settings, so the revision does
// not count them.
func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	h.getSettingsOf(w, r, p, obj, wholeResource)
}

// getSettingsOf serves a read of the settings of obj that group shows: each
// setting of the scope for the whole resource, or the settings of a view.
func (h *Handler) getSettingsOf(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, group settingsGroup,
) {
	ctx := r.Context()

	if h.settings == nil {
		h.writeError(ctx, w, errSettingsUnavailable)

		return
	}

	res, err := h.settings.Get(ctx, settingScope(obj))
	if err != nil {
		h.writeError(ctx, w, settingsError(err))

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", settingsETag(res.Revision))

	readable := readableSettings(h.hiddenSettings(ctx, p, obj), res)
	body := group.of(h.scopeSettings(obj, readable))

	if obj.Namespace() == "" && group == wholeResource {
		h.writeJSON(ctx, w, http.StatusOK, h.installationSettings(body))

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, body)
}

// patchSettings serves PATCH /api/dustpan/v1/settings and the namespace form.
// The body is a JSON merge patch: a member sets the database value of a
// setting, and null deletes it. All members change, or none do. It answers 200
// with the new resource and its ETag, also for a patch that changes nothing,
// which writes no audit entry and keeps the revision. A change that reduces
// security needs a fresh authentication. Any other refused change changes
// nothing and writes one failure entry.
//
// A request with no Idempotency-Key is refused with 400 before any change. The
// request runs inside the idempotency middleware. The
// store keeps the answer in the transaction of the change, so a replay with the
// same body answers the stored result and writes nothing. The same key with
// another body or another If-Match is refused with 422. The caller is
// authorized before this handler runs: a replay never skips that check.
func (h *Handler) patchSettings(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	h.patchSettingsOf(w, r, p, obj, wholeResource)
}

// patchSettingsOf serves a change of the settings of obj that group shows. A
// view takes only the keys of its group: any other key answers 400
// settings.key-unknown, and nothing changes.
func (h *Handler) patchSettingsOf(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, group settingsGroup,
) {
	ctx := r.Context()

	if h.settings == nil {
		h.writeError(ctx, w, errSettingsUnavailable)

		return
	}

	// The store calls build in the transaction of the change. The check of the
	// permissions reads the store and can write an audit entry, so it runs
	// before: inside, it would wait for the lock that the change holds.
	target := h.settingsTargetFor(ctx, p, obj, group)

	h.keyed(w, r, p, keyedCall{
		objectID: "",
		build: func(result any) (idempotency.Answer, error) {
			return h.settingsAnswer(target, result)
		},
		serve: func(w http.ResponseWriter, r *http.Request) {
			h.writeSettingsPatch(w, r, p, target)
		},
		required: true,
	})
}

// errSettingsResult reports a result of a settings change that is not a
// setting.Result.
var errSettingsResult = errors.New("the settings change passed a result of another type")

// settingsAnswer makes the stored answer of a change from its result. The
// stored answer and the sent answer are one. It leaves out each hidden setting
// of target. The store calls it in the transaction of the change, so it must
// not use the store.
func (h *Handler) settingsAnswer(target settingsTarget, result any) (idempotency.Answer, error) {
	res, ok := result.(setting.Result)
	if !ok {
		return idempotency.Answer{}, errSettingsResult
	}

	obj := target.obj
	body := target.group.of(h.scopeSettings(obj, readableSettings(target.hidden, res.Resource)))

	answer, err := jsonAnswer(http.StatusOK, 0, body, "")
	if err != nil {
		return idempotency.Answer{}, err
	}

	// The revision 0 is a valid ETag, which jsonAnswer leaves out.
	answer.Headers["Etag"] = settingsETag(res.Resource.Revision)

	return answer, nil
}

// writeSettingsPatch runs the change of a PATCH and writes its answer.
func (h *Handler) writeSettingsPatch(
	w http.ResponseWriter, r *http.Request, p identity.Principal, target settingsTarget,
) {
	ctx := r.Context()
	obj := target.obj
	scope := settingScope(obj)

	patch, revision, err := h.readSettingsPatch(w, r, scope)
	if err != nil {
		h.refuseSettings(w, r, p, obj, err)

		return
	}

	if groupErr := target.group.holds(patch); groupErr != nil {
		h.refuseSettings(w, r, p, obj, settingsError(groupErr))

		return
	}

	if authErr := h.authorizeSettingEdits(ctx, p, obj, patch); authErr != nil {
		h.refuseSettings(w, r, p, obj, authErr)

		return
	}

	if lockErr := h.checkIPAllowlistLockout(ctx, scope, patch); lockErr != nil {
		h.refuseSettings(w, r, p, obj, lockErr)

		return
	}

	if lockErr := h.checkLocalPasswordLockout(ctx, scope, patch); lockErr != nil {
		h.refuseSettings(w, r, p, obj, lockErr)

		return
	}

	res, err := h.applySettings(r, p, obj, patch, revision)
	if err != nil {
		h.refuseSettings(w, r, p, obj, err)

		return
	}

	answer, err := h.settingsAnswer(target, res)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	writeAnswer(w, answer)
}

// settingExtraActions maps a setting of the level to the action that a change
// of it needs besides the manage-settings action of the scope. The restore
// access setting widens which restores replace the access tables, so only a
// holder of the action that guards that replace may change it. Full sync gives
// the identity provider the right to fill each group, so its change needs the
// action that guards the sign-in. The list of a
// namespace shows and sets the network reach of the namespace, so only a
// holder of namespace:manage-ip-allowlist may change it.
func settingExtraActions(level setting.Level) map[string]identity.Action {
	if level == setting.LevelNamespace {
		return map[string]identity.Action{
			ipallow.SettingNamespace: identity.ActionNamespaceManageIPAllowlist,
		}
	}

	return map[string]identity.Action{
		backup.SettingRestoreAccessTables: identity.ActionServerRestoreAccess,
		principal.SettingFullSync:         identity.ActionServerManageSignIn,
	}
}

// checkFullSyncCaller refuses a change of full sync by a caller that is not a
// site administrator. Full sync lets the identity provider add a member to the
// group of the site administrators, so a caller with less could raise itself.
//
// Defense in depth: this check does not rely on the extra action of the
// setting, which a custom role can hold. The refusal of a job relies neither on
// the authorizer nor on the recorder of the API.
func (h *Handler) checkFullSyncCaller(ctx context.Context, p identity.Principal) error {
	if err := identity.RefuseJobChange("", &p); err != nil {
		return err
	}

	ok, err := access.IsSiteAdministrator(ctx, h.authz, p)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: only a site administrator can change this setting", identity.ErrDenied)
	}

	return nil
}

// settingsTargetFor returns the target of a call of p on the settings of obj.
// It is the only constructor of a settingsTarget: a target with no hidden
// settings shows each setting.
func (h *Handler) settingsTargetFor(
	ctx context.Context, p identity.Principal, obj identity.Object, group settingsGroup,
) settingsTarget {
	return settingsTarget{obj: obj, group: group, hidden: h.hiddenSettings(ctx, p, obj)}
}

// hiddenSettings returns the keys of the settings of obj whose extra action
// (settingExtraActions) p does not hold on the object of the scope. The list
// of a namespace shows the network layout of the operator, so only a holder of
// namespace:manage-ip-allowlist reads it. Fail closed: with no authorizer, or
// on any error of the check, the setting is hidden.
func (h *Handler) hiddenSettings(ctx context.Context, p identity.Principal, obj identity.Object) map[string]bool {
	scope := settingScope(obj)
	if scope.IsInstallation() {
		return nil
	}

	target := identity.NamespaceObject(scope.Namespace)
	hidden := make(map[string]bool)

	for key, action := range settingExtraActions(scope.Level()) {
		if h.authz == nil || identity.Probe(ctx, h.authz, p, action, target) != nil {
			hidden[key] = true
		}
	}

	return hidden
}

// readableSettings returns res without the settings of hidden.
func readableSettings(hidden map[string]bool, res setting.Resource) setting.Resource {
	items := make([]setting.Item, 0, len(res.Items))

	for i := range res.Items {
		if !hidden[res.Items[i].Key] {
			items = append(items, res.Items[i])
		}
	}

	return setting.Resource{Items: items, Revision: res.Revision}
}

// authorizeSettingEdits checks, at the point of use, the extra action of each
// edit of patch, on the object of the scope. The route authorized the
// manage-settings action of the scope already. Defense in depth: this check
// does not rely on the route row, the fresh-step rule of the settings service
// or the restore step, and it fails closed when the server has no authorizer.
// A denied edit changes nothing.
func (h *Handler) authorizeSettingEdits(
	ctx context.Context, p identity.Principal, obj identity.Object, patch setting.Patch,
) error {
	scope := settingScope(obj)
	target := identity.ServerObject()

	if !scope.IsInstallation() {
		target = identity.NamespaceObject(scope.Namespace)
	}

	extra := settingExtraActions(scope.Level())

	for _, edit := range patch {
		action, ok := extra[edit.Key]
		if !ok {
			continue
		}

		if h.authz == nil {
			return identity.ErrDenied
		}

		if err := h.authz.Authorize(ctx, p, action, target); err != nil {
			return fmt.Errorf("change setting %s: %w", edit.Key, err)
		}

		if edit.Key != principal.SettingFullSync || !scope.IsInstallation() {
			continue
		}

		if err := h.checkFullSyncCaller(ctx, p); err != nil {
			return fmt.Errorf("change setting %s: %w", edit.Key, err)
		}
	}

	return nil
}

// readSettingsPatch reads and checks the request of a PATCH: the content type,
// the size of the body, the patch with every value, and the If-Match header.
func (h *Handler) readSettingsPatch(
	w http.ResponseWriter, r *http.Request, scope setting.Scope,
) (setting.Patch, int64, error) {
	if !mergePatchContentType(r) {
		w.Header().Set("Accept-Patch", mergePatchType)

		return nil, 0, errSettingsMediaType
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, setting.MaxBodyBytes))
	if tooLarge, isLimit := errors.AsType[*http.MaxBytesError](err); isLimit && tooLarge.Limit > 0 {
		return nil, 0, errSettingsTooLarge
	}

	if err != nil {
		return nil, 0, errSettingsBody
	}

	patch, err := setting.ParsePatch(body, h.settings.Registry(), scope.Level())
	if err != nil {
		return nil, 0, settingsError(err)
	}

	revision, err := settingsIfMatch(r)
	if err != nil {
		return nil, 0, err
	}

	return patch, revision, nil
}

// applySettings applies patch. A change that reduces security first answers
// setting.ErrFreshStepRequired from the service, with nothing written. Then
// the request proves a fresh authentication, and the change runs again with it.
//
// Each error of a change goes through settingsChangeError here, once, so the
// change with the fresh authentication gets the same answers as the first
// one.
func (h *Handler) applySettings(
	r *http.Request, p identity.Principal, obj identity.Object, patch setting.Patch, revision int64,
) (setting.Result, error) {
	res, err := h.runSettingsChange(r, p, obj, patch, revision)

	return res, settingsChangeError(err)
}

// runSettingsChange runs the change of applySettings and returns the errors
// of the service as they are.
func (h *Handler) runSettingsChange(
	r *http.Request, p identity.Principal, obj identity.Object, patch setting.Patch, revision int64,
) (setting.Result, error) {
	scope := settingScope(obj)
	req := setting.PatchRequest{Entry: h.settingsEntry(r, p, obj), IfMatch: revision, Fresh: setting.FreshStepMissing}

	// Defense in depth: the settings service refuses the same change without
	// setting.FreshStepPassed. This check runs before the service and does not
	// rely on it, so that a fault of its rule cannot write the change.
	if h.signIn == nil {
		if err := h.checkFreshAuthOff(r.Context(), scope, patch); err != nil {
			return setting.Result{Resource: setting.Resource{Items: nil, Revision: 0}, Changed: nil}, err
		}
	}

	res, err := h.settings.Patch(r.Context(), scope, patch, req)
	if !errors.Is(err, setting.ErrFreshStepRequired) {
		return res, err
	}

	if freshErr := h.requireFreshStep(r); freshErr != nil {
		return setting.Result{Resource: setting.Resource{Items: nil, Revision: 0}, Changed: nil}, freshErr
	}

	// The server did not ask for the fresh step because the installation has
	// no console sign-in. The audit entry of the change records it and the
	// cause, so a person can see why the change needed no step.
	if h.signIn == nil {
		req.Entry.Changes = append(req.Entry.Changes, freshStepSkipped(h.consoleSignIn))
		req.Fresh = setting.FreshStepNotAsked

		res, err = h.settings.Patch(r.Context(), scope, patch, req)
		if errors.Is(err, setting.ErrFreshStepRequired) {
			// The service refuses only the change that turns freshAuthEnabled
			// off here, because it knows that no step was asked for.
			return res, errFreshAuthOffNoSignIn
		}

		return res, err
	}

	req.Fresh = setting.FreshStepPassed

	return h.settings.Patch(r.Context(), scope, patch, req)
}

// checkFreshAuthOff refuses a patch that turns freshAuthEnabled of the
// installation off while it is on, for an installation with no console
// sign-in. It answers 403 with the option that turns the setting off. A delete
// of a database value that a lock to on hides counts too: a later start
// without the lock would turn the setting off.
//
// Fail closed: while the policy requires the step, or cannot be read, each
// value other than on counts. A patch that sets a locked key goes on to the
// service, which answers that the key is locked.
func (h *Handler) checkFreshAuthOff(ctx context.Context, scope setting.Scope, patch setting.Patch) error {
	if !scope.IsInstallation() {
		return nil
	}

	// A patch holds each key once.
	for _, edit := range patch {
		on, err := strconv.ParseBool(edit.Value)
		if edit.Key == setting.SettingFreshAuthEnabled && (edit.Delete || err != nil || !on) {
			return h.checkFreshAuthOffEdit(ctx, scope, edit)
		}
	}

	return nil
}

// checkFreshAuthOffEdit is checkFreshAuthOff for the edit that turns the
// setting off or deletes its value.
func (h *Handler) checkFreshAuthOffEdit(ctx context.Context, scope setting.Scope, edit setting.Edit) error {
	if !h.freshRequired(ctx) {
		return nil
	}

	item, err := h.settings.Effective(ctx, scope, setting.SettingFreshAuthEnabled)

	switch {
	case errors.Is(err, setting.ErrUnknownKey):
		// The installation does not declare the setting. The service refuses
		// the key.
		return nil
	case err != nil:
		return fmt.Errorf("read the setting %s: %w", setting.SettingFreshAuthEnabled, err)
	case item.Locked && (!edit.Delete || !item.HasDatabaseValue || isOff(item.DatabaseValue)):
		return nil
	default:
		return errFreshAuthOffNoSignIn
	}
}

// isOff reports whether text is the value off of a bool setting. A text that
// is not a bool is not off.
func isOff(text string) bool {
	on, err := strconv.ParseBool(text)

	return err == nil && !on
}

// settingsChangeError maps an error of a settings change to its answer. The
// transaction of a change applies the rule of a sign-in path, so a refusal of
// the rule gets the answer of the rule; any other error goes to
// settingsError.
func settingsChangeError(err error) error {
	switch {
	case errors.Is(err, localuser.ErrNoSignInPath):
		return errNoSignInPath
	case errors.Is(err, access.ErrLastSiteAdministrator):
		return errLastAdministratorSignIn
	case errors.Is(err, localuser.ErrSignInPathUnavailable):
		return errSignInPathUnknown
	case errors.Is(err, setting.ErrFreshStepRequired):
		// Defense in depth: runSettingsChange asks for the step before it sends
		// the change again. A refusal of the service still answers 403.
		return errFreshStepRequired
	default:
		return settingsError(err)
	}
}

// requireFreshStep checks the fresh authentication of the request for a
// change that reduces security. An installation with no console sign-in has
// no authentication step to ask for, so the change needs none.
// checkFreshAuthOff holds the one exception. Otherwise a
// request with an access token answers 403 with mfa.fresh-step-required, and
// a console session whose sign-in is too old answers the same 403 with the
// path of a new sign-in. With the setting freshAuthEnabled off, the change
// needs no step. The change of freshAuthEnabled from on to off happens while
// the setting is on, so it always needs the step.
func (h *Handler) requireFreshStep(r *http.Request) error {
	if h.signIn == nil {
		return nil
	}

	return requireFresh(r.WithContext(h.withFreshness(r.Context())))
}

// settingsEntry returns the audit entry of the caller p for a change of the
// settings of obj. The service sets the scope, the time, the kind and the
// outcome, and the store sets the action and the changed keys.
func (h *Handler) settingsEntry(r *http.Request, p identity.Principal, obj identity.Object) audit.Entry {
	entry := callerEntry(r, p, manageAction(obj))
	entry.Object = obj.String()

	return entry
}

// refuseSettings answers the refusal err of a PATCH and writes one failure
// entry for the refused change, best effort: a lost entry never changes the
// answer. A change that the revision refuses with 412 changes nothing and is
// no failure of the caller, so it writes no entry. A request that the server
// cannot attribute to a change (a store in maintenance mode answers 503)
// writes none either, except a change that the server cannot check for a
// lock-out: that 503 is a denial and writes a denied entry. The entry names no
// value of the request.
func (h *Handler) refuseSettings(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, err error,
) {
	coded, ok := errors.AsType[*codedError](err)
	refused := ok && coded.status < http.StatusInternalServerError && coded.status != http.StatusPreconditionFailed

	// A sign-in that is too old refuses the change with 403, and it is a
	// refusal of the caller as well.
	// A change that the server cannot check for a lock-out is refused, and
	// the refusal is a denial with an entry too.
	// The check of the extra action of a key refuses a caller that the route
	// let in. Fail closed: the refusal is a denial with an entry.
	denied := errors.Is(err, identity.ErrDenied)

	if refused || denied || errors.Is(err, errReauthenticate) || errors.Is(err, errSignInPathUnknown) {
		outcome := audit.OutcomeFailure
		reason := ""

		if denied {
			outcome = audit.OutcomeDenied
		}

		if isSettingsLockout(err) || errors.Is(err, errFreshAuthOffNoSignIn) {
			// The server refused the change on a rule, so the entry says denied
			// and names the rule by its error code.
			outcome = audit.OutcomeDenied
			reason = coded.code
		}

		h.appendObjectChangeReason(r, p, obj, serverChange{
			at: h.now(), action: manageAction(obj), object: obj.String(), outcome: outcome,
		}, reason)
	}

	h.writeError(r.Context(), w, err)
}

// freshStepSkippedKey is the key of the audit change that records a fresh step
// that the server did not ask for.
const freshStepSkippedKey = "freshStep"

// freshStepSkipped returns the audit change of a change of a setting that
// needed a fresh step, on an installation with no console sign-in for the
// cause c.
func freshStepSkipped(c consolesignin.Condition) audit.Change {
	return audit.Change{
		Key: freshStepSkippedKey, Old: nil,
		New:   "not asked: the installation has no console sign-in: " + string(consoleSignInOffCause(c)),
		Layer: "", TakesEffect: "",
	}
}
