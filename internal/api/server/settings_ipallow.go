package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errIPAllowlistEmptyList refuses a change that leaves the IP allowlists on
// with an installation list that is empty or does not decode. The text names
// the setting and the recovery step.
var errIPAllowlistEmptyList = &codedError{
	status: http.StatusBadRequest, code: errcode.IPAllowlistEmptyList, args: nil,
	message: "the change leaves the IP allowlists on with an installation list that is empty or does not " +
		"decode: set " + ipallow.SettingInstallation + " to a list in the same change, or do not turn " +
		ipallow.SettingEnabled + " on",
}

// errIPAllowlistCallerNotListed refuses a change that leaves the IP allowlists
// on with an installation list that does not contain the address of the
// caller.
var errIPAllowlistCallerNotListed = &codedError{
	status: http.StatusBadRequest, code: errcode.IPAllowlistCallerNotListed, args: nil,
	message: "the change leaves the IP allowlists on with an installation list that does not contain the " +
		"address of the caller: add the address of the caller to " + ipallow.SettingInstallation +
		" in the same change, or do not turn " + ipallow.SettingEnabled + " on",
}

// checkIPAllowlistLockout refuses a change of the installation settings that
// leaves ipAllowlist.enabled on with an effective installation list that is
// empty, does not decode, or does not contain the client address of the
// caller. Fail closed: a value that it cannot read refuses the change. The
// change writes nothing.
//
// Defense in depth: the runtime gate denies each request with a credential
// when the lists are on and the installation list is empty. This check stays
// so that no change can put the installation in that state. It does not rely
// on the gate, on the check of the start or on the check of one value.
func (h *Handler) checkIPAllowlistLockout(
	ctx context.Context, scope setting.Scope, patch setting.Patch,
) error {
	if scope.Level() != setting.LevelInstallation || !patchTouchesIPAllowlist(patch) {
		return nil
	}

	current, err := h.settings.Get(ctx, scope)
	if err != nil {
		return settingsError(err)
	}

	// Fail closed: a switch value that does not parse counts as on.
	on, parseErr := strconv.ParseBool(valueAfter(current.Items, patch, ipallow.SettingEnabled))
	if parseErr == nil && !on {
		return nil
	}

	list, err := ipallow.DecodeList(valueAfter(current.Items, patch, ipallow.SettingInstallation))
	// Defense in depth: DecodeList returns an empty list with its error today.
	// The error test stays so that a change of DecodeList cannot let a list that
	// does not decode pass. It does not rely on the check of each value, on the
	// check of the start or on the gate.
	if err != nil || list.IsEmpty() {
		return errIPAllowlistEmptyList
	}

	// The address is the one that the gate checks: the middleware sets it from
	// the peer, and from a forwarded header only for a trusted peer.
	if !list.Contains(clientip.FromContext(ctx)) {
		return errIPAllowlistCallerNotListed
	}

	return nil
}

// patchTouchesIPAllowlist reports whether patch changes the switch or the
// installation list.
func patchTouchesIPAllowlist(patch setting.Patch) bool {
	for _, edit := range patch {
		if edit.Key == ipallow.SettingEnabled || edit.Key == ipallow.SettingInstallation {
			return true
		}
	}

	return false
}

// valueAfter returns the effective value of key after patch. A locked setting
// keeps its value, as the service refuses the edit. A deleted database value
// falls back to the default.
func valueAfter(items []setting.Item, patch setting.Patch, key string) string {
	var item setting.Item

	for i := range items {
		if items[i].Key == key {
			item = items[i]
		}
	}

	if item.Locked {
		return item.Value
	}

	for _, edit := range patch {
		if edit.Key != key {
			continue
		}

		if edit.Delete {
			return item.Default
		}

		return edit.Value
	}

	return item.Value
}

// isIPAllowlistLockout reports whether err is the refusal of a lock-out.
func isIPAllowlistLockout(err error) bool {
	return errors.Is(err, errIPAllowlistEmptyList) || errors.Is(err, errIPAllowlistCallerNotListed)
}

// scopeSettings includes the installation lock in the namespace answer.
// It stays outside the namespace registry, so a namespace write can never
// override the switch. Build the row from the static boolean alone. The
// installation list, stored value and operator configuration stay private.
func (h *Handler) scopeSettings(obj identity.Object, res setting.Resource) settingsBody {
	out := settingsOf(res)
	// Defense in depth: the namespace-only check. The installation answer
	// keeps the exact source of the switch, so the generic static row never
	// replaces it. The !found check below stays too; this check does not rely
	// on it, nor on the routes that send only a namespace object here.
	if obj.Namespace() == "" || h.lockRecorder == nil {
		return out
	}
	lock := h.lockRecorder.IPAllowlistLock()
	if !lock.Locked {
		return out
	}
	decl, ok := h.settings.Registry().Lookup(setting.LevelInstallation, ipallow.SettingEnabled)
	if !ok {
		return out
	}
	item := setting.Effective(decl, nil, &setting.StaticValue{
		Source: "static", By: "static", Value: strconv.FormatBool(lock.On),
	})
	item.Database = false
	idx, found := slices.BinarySearchFunc(
		out.Settings,
		item.Key,
		func(row settingBody, key string) int { return strings.Compare(row.Key, key) },
	)
	// Defense in depth: one row for each key. A resource that already has the
	// key keeps its row unchanged, so no second row can contradict it. This
	// check does not rely on the namespace-only check above, nor on the
	// namespace registry that has no such key today.
	if !found {
		out.Settings = slices.Insert(out.Settings, idx, settingOf(&item))
	}
	return out
}
