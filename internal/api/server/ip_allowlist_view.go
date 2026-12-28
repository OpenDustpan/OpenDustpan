package server

import (
	"fmt"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/setting"
)

// settingsGroup is the prefix of the keys that a view of the settings
// resource shows. The empty group is the whole resource.
type settingsGroup string

// The groups of the settings resource.
const (
	// wholeResource shows each setting of the scope.
	wholeResource settingsGroup = ""
	// ipAllowlistGroup shows the settings of the IP allowlists.
	ipAllowlistGroup settingsGroup = "ipAllowlist."
)

// settingsTarget is the object of a settings route, the group that the route
// shows, and the settings that the caller may not read.
type settingsTarget struct {
	obj    identity.Object
	group  settingsGroup
	hidden map[string]bool
}

// of returns body with the settings of the group only, and the same revision.
func (g settingsGroup) of(body settingsBody) settingsBody {
	if g == wholeResource {
		return body
	}

	out := settingsBody{Revision: body.Revision, Settings: make([]settingBody, 0, len(body.Settings))}

	for i := range body.Settings {
		if strings.HasPrefix(body.Settings[i].Key, string(g)) {
			out.Settings = append(out.Settings, body.Settings[i])
		}
	}

	return out
}

// holds refuses a patch with a key outside the group, with
// setting.ErrUnknownKey. The key is the key of a declaration: the parse of the
// patch refused any other key first.
func (g settingsGroup) holds(patch setting.Patch) error {
	if g == wholeResource {
		return nil
	}

	for _, edit := range patch {
		if !strings.HasPrefix(edit.Key, string(g)) {
			return fmt.Errorf("%w: %s is not a setting of this view", setting.ErrUnknownKey, edit.Key)
		}
	}

	return nil
}

// ipAllowlistViewPath is the view of the IP allowlist of a namespace in the
// settings resource of the namespace.
const ipAllowlistViewPath = "/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist"

// ipAllowlistViewRoutes returns the rows of the view of the IP allowlist of a
// namespace. The view reads and changes the settings resource of the
// namespace: the same revision, ETag, audit entry and rules. It shows and
// takes the keys of the group ipAllowlist. only. A read and a change need the
// settings action of the namespace and namespace:manage-ip-allowlist.
func (h *Handler) ipAllowlistViewRoutes() []Route {
	list := identity.ActionNamespaceManageIPAllowlist

	return []Route{
		{
			Method: http.MethodGet, Path: ipAllowlistViewPath, Scope: ScopeAuthorized,
			Actions: []identity.Action{identity.ActionNamespaceReadSettings, list}, Resolve: resolveNamespacePath,
			ActionsFor: nil, OpaqueDenial: false,
			Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
				h.getSettingsOf(w, r, p, obj, ipAllowlistGroup)
			},
		},
		{
			Method: http.MethodPatch, Path: ipAllowlistViewPath, Scope: ScopeAuthorized,
			Actions: []identity.Action{identity.ActionNamespaceManageSettings, list}, Resolve: resolveNamespacePath,
			ActionsFor: nil, OpaqueDenial: false,
			Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
				h.patchSettingsOf(w, r, p, obj, ipAllowlistGroup)
			},
		},
	}
}
