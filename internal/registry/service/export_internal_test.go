package service

import (
	"context"
	"io"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// ReasonOfRefusal returns the reason class of a refused publish, and reports
// whether the error is a refusal.
func ReasonOfRefusal(err error) (string, bool) {
	return refusalReason(err)
}

// SetPublishWait sets the bound of the wait of a publish for a delete of the
// same content.
func (s *Service) SetPublishWait(d time.Duration) { s.publishWait = d }

// NamespaceOfRefusal returns the name of the namespace of a refusal, and whether c
// holds a grant that applies to it, so that the external tests can send a
// request to that check that no other method lets through.
func (s *Service) NamespaceOfRefusal(ctx context.Context, c *Caller, ns namespace.Name) (namespace.Name, bool) {
	rec, held := s.grantedNamespace(ctx, c, ns)

	return rec.Name, held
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

// NewPluginRef returns a reference whose download is the archive of rel in rec
// for req, built by newPluginDownload, so that the external tests reach the
// checks of that constructor and send a reference with a stored archive of
// their choice to StreamPluginArchive.
func NewPluginRef(rec namespace.Namespace, rel registry.Release, req PluginRequest) (PluginRef, error) {
	return MisroutedPluginRef(rec, rel, req, req)
}

// ErrDownloadAudit is the error of a download whose success entry cannot be
// written.
var ErrDownloadAudit = errDownloadAudit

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

// WithNilSpool makes the spool step of s return no file and no error, as a
// faulty change of checkedSpool would, so that an external test reaches the
// spool guard of StreamPluginArchive through StreamPluginArchive.
func WithNilSpool(s *Service) {
	s.spoolBlob = func(context.Context, *Caller, PluginRequest, *pluginDownload) (*spoolFile, string, error) {
		return nil, "", nil
	}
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

// VerifyPluginRoles runs verifyPlugin of s alone on a plugin publish of
// aws-extra 1.0.0 in rec, with one staged file for each role. The request check
// does not run, so the input reaches verifyPlugin as if that check failed to
// refuse it.
func VerifyPluginRoles(ctx context.Context, s *Service, c *Caller, rec namespace.Namespace, roles ...FileRole) error {
	staged := make([]StagedFile, 0, len(roles))

	for _, role := range roles {
		token, err := newToken()
		if err != nil {
			return err
		}

		staged = append(staged, StagedFile{Role: role, Name: "file-" + string(role), Token: token})
	}

	files, err := stagedKeys(rec.ID, staged)
	if err != nil {
		return err
	}

	view, err := s.scope(rec)
	if err != nil {
		return err
	}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: "aws-extra", System: ""}
	req := PublishRequest{
		NamespaceID: "",
		Namespace:   rec.Name,
		Name:        "aws-extra",
		Version:     "1.0.0",
		Protocols:   nil,
		Files:       staged,
	}

	_, err = s.verifyPlugin(ctx, c, publishing{view: view, req: req, addr: addr, files: files, rec: rec})

	return err
}

// CheckPluginPublishRequest runs the request check of PublishPlugin alone, for
// the external tests that prove each of its refusals with no other layer.
func CheckPluginPublishRequest(req PluginPublishRequest) error {
	_, err := checkPluginRequest(req)

	return err
}

// SetSpoolDir makes s create its plugin spool files in dir. Call it before the
// first download, so that an external test can list the directory and check
// that no spool file keeps a name.
func SetSpoolDir(s *Service, dir string) {
	s.spoolDir = dir
}

// AllowedRequestFields returns the fields of req that an audit entry may hold, as
// recordPlugin and readDenialChanges write them.
func AllowedRequestFields(rec namespace.Namespace, req PluginRequest) PluginRequest {
	return recordable(rec, req)
}

// RecordPluginEntry writes the audit entry of a download of req in rec through
// recordPlugin alone, as if no earlier check had refused a hostile field.
func RecordPluginEntry(ctx context.Context, s *Service, c *Caller, rec namespace.Namespace, req PluginRequest) bool {
	return s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &req, arch: nil}, audit.OutcomeSuccess, "")
}

// SpoolGateForTest is the gate of the open download spools, so that the
// external tests reach its checks without the service in front of it.
type SpoolGateForTest struct{ g *spoolGate }

// NewSpoolGateForTest returns a gate with n slots and perHolder slots for each
// principal, as New makes it.
func NewSpoolGateForTest(n, perHolder int) SpoolGateForTest {
	return SpoolGateForTest{g: newSpoolGate(n, perHolder)}
}

// AcquireFor takes a slot for the principal holder. It returns the error and
// the fixed reason of a refusal.
func (g SpoolGateForTest) AcquireFor(holder string) (func(), string, error) {
	return refusalParts(g.g.acquireFor(holder))
}

// AcquireUnowned takes a slot for a download that no principal holds.
func (g SpoolGateForTest) AcquireUnowned() (func(), string, error) {
	return refusalParts(g.g.acquireUnowned())
}

func refusalParts(release func(), refused *pluginRefusal) (func(), string, error) {
	if refused != nil {
		return nil, refused.reason, refused.err
	}

	return release, "", nil
}
