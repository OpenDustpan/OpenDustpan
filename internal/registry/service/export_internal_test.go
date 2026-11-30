package service

import (
	"io"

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

// ReasonOfPluginRefusal returns the reason class of a refused plugin publish.
func ReasonOfPluginRefusal(err error) string {
	return pluginRefusalReason(err)
}

// StoreFailureOf marks err as a store error, as PublishPlugin does at its
// store calls.
func StoreFailureOf(err error) error {
	return markStoreFailure(err)
}

// RequireNilSpool runs the spool check of StreamPluginArchive on a nil spool.
func RequireNilSpool() error {
	return requireSpool(nil)
}

// PluginArchiveCheck runs the content check of one plugin archive alone.
func PluginArchiveCheck(name string, data []byte) error {
	return checkPluginArchive(name, data)
}

// StreamBoundCheck runs the bound check of the tar stream on a reader with n
// bytes left.
func StreamBoundCheck(name string, n int64) error {
	return streamWithinBound(name, &io.LimitedReader{R: nil, N: n})
}

// CheckPluginPublishRequest runs the request check of PublishPlugin alone, for
// the external tests that prove each of its refusals with no other layer.
func CheckPluginPublishRequest(req PluginPublishRequest) error {
	_, err := checkPluginRequest(req)

	return err
}
