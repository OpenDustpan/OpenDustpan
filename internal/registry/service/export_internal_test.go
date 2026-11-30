package service

import (
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// ReasonOfRefusal returns the reason class of a refused publish, and reports
// whether the error is a refusal.
func ReasonOfRefusal(err error) (string, bool) {
	return refusalReason(err)
}

// MisroutedPluginRef returns a reference whose download is the archive of rel in
// rec for down, and whose request is req. The two name different namespaces, as
// no call of ResolvePluginArchive can make them, so the external tests can send
// that reference to the namespace guard of StreamPluginArchive.
func MisroutedPluginRef(
	rec namespace.Namespace, rel registry.Release, down, req PluginRequest,
) (PluginRef, error) {
	var none PluginRef

	dl, err := newPluginDownload(rec, rel, down)
	if err != nil {
		return none, err
	}

	return PluginRef{req: req, dl: dl}, nil
}

// CheckPluginPublishRequest runs the request check of PublishPlugin alone, for
// the external tests that prove each of its refusals with no other layer.
func CheckPluginPublishRequest(req PluginPublishRequest) error {
	_, err := checkPluginRequest(req)

	return err
}
