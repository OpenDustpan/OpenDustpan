package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// errAuditDown is the failure of the audit store of these tests.
var errAuditDown = errors.New("audit store is down")

// internalBlobs is a blob store that answers every Get with data and counts
// the calls.
type internalBlobs struct {
	blob.Store

	data []byte
	gets *atomic.Int32
}

func (b internalBlobs) Get(context.Context, blob.Key) (io.ReadCloser, error) {
	b.gets.Add(1)

	return io.NopCloser(bytes.NewReader(b.data)), nil
}

// internalAudit is an audit store that fails each append when fail is set.
type internalAudit struct{ fail bool }

func (a internalAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if a.fail {
		return audit.Entry{}, errAuditDown
	}

	return e, nil
}

// allowAll is an authorizer that allows each action.
type allowAll struct{}

func (allowAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// internalNamespace returns the namespace record of name.
func internalNamespace(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC), ID: namespace.NewID(), Name: name,
		PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// internalServer is an installation-scope audit store that keeps nothing.
type internalServer struct{}

func (internalServer) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	return e, nil
}

// internalService returns a service over blobs and aud. The other ports are
// never called by the tests of this file.
func internalService(t *testing.T, blobs blob.Store, aud Auditor) *Service {
	t.Helper()

	s, err := New(Config{
		Store: struct{ registry.Store }{nil}, Keys: struct{ registry.KeyStore }{nil},
		Verifier: struct{ registry.SignatureVerifier }{nil}, Inspector: struct{ registry.KeyInspector }{nil},
		Blobs: blobs, Namespaces: struct{ Namespaces }{nil}, Authorizer: allowAll{}, Audit: aud,
		ServerAudit: internalServer{}, DenialLimiter: nil,
		Logger: slog.New(slog.DiscardHandler), OnAuditFailure: func() {}, Now: nil,
		MaxArchiveBytes: 0, MaxReleaseBytes: 0, MaxModuleArchiveBytes: 0,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return s
}

// internalCaller returns a caller with a subject.
func internalCaller() *Caller {
	var c Caller

	c.Principal.Subject = "user:ada"

	return &c
}

// verifyPluginInput returns a service and a plugin publish of files with the
// given roles. Each staged file holds data. The request check does not run,
// so the input reaches verifyPlugin as if that check failed to refuse it.
func verifyPluginInput(t *testing.T, data []byte, roles ...FileRole) (*Service, publishing) {
	t.Helper()

	s := internalService(t, internalBlobs{Store: nil, data: data, gets: new(atomic.Int32)}, internalAudit{fail: false})
	rec := internalNamespace(namespace.Name("acme"))

	staged := make([]StagedFile, 0, len(roles))

	for _, role := range roles {
		token, err := newToken()
		if err != nil {
			t.Fatalf("new token: %v", err)
		}

		staged = append(staged, StagedFile{Role: role, Name: "file-" + string(role), Token: token})
	}

	files, err := stagedKeys(rec.ID, staged)
	if err != nil {
		t.Fatalf("staged keys: %v", err)
	}

	view, err := s.scope(rec)
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: "aws-extra", System: ""}
	req := PublishRequest{Namespace: rec.Name, Name: "aws-extra", Version: "1.0.0", Protocols: nil, Files: staged}

	return s, publishing{view: view, req: req, addr: addr, files: files, rec: rec}
}

// TestVerifyPlugin_refusesWithoutTheRequestCheck sends input that the request
// check refuses directly to verifyPlugin. verifyPlugin must refuse it alone
// with ErrBadRequest, before the signature check. It fails when the check of
// a missing checksums file or signature, or the check of a manifest file, is
// removed from verifyPlugin.
func TestVerifyPlugin_refusesWithoutTheRequestCheck(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		roles []FileRole
	}{
		{name: "no signature", roles: []FileRole{RoleSums}},
		{name: "no checksums file", roles: []FileRole{RoleSignature}},
		{name: "a manifest file", roles: []FileRole{RoleSums, RoleSignature, RoleManifest}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, p := verifyPluginInput(t, []byte("{}\n"), tc.roles...)

			_, err := s.verifyPlugin(t.Context(), internalCaller(), p)
			if !errors.Is(err, ErrBadRequest) {
				t.Fatalf("verifyPlugin = %v, want %v", err, ErrBadRequest)
			}
		})
	}
}
