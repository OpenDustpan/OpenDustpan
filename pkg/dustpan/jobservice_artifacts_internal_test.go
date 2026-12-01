package dustpan

import (
	"bytes"
	"errors"
	"testing"
	"time"

	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestJobServiceWiresTheArtifactStore checks that the server gives the job
// service the store of job logs when it has every port, and none when a port
// is missing. With the store, a redaction of an unknown job is job.ErrNotFound:
// the service got past the check of the store. Without a blob store, the
// service answers job.ErrUnsupported, which the route answers with 501 and the
// code job.unsupported.
func TestJobServiceWiresTheArtifactStore(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		blobs     bool
		wantStore bool
		want      error
	}{
		{name: "every port", blobs: true, wantStore: true, want: job.ErrNotFound},
		{name: "no blob store", blobs: false, wantStore: false, want: job.ErrUnsupported},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, svc := artifactWiring(t)

			if tc.blobs {
				setArtifactBlobStore(t, cfg)
			}

			store, ok, err := newJobArtifactStore(svc, cfg)
			if err != nil || ok != tc.wantStore || (store != nil) != tc.wantStore {
				t.Fatalf("newJobArtifactStore = %v, %v, %v, want a store: %v", store, ok, err, tc.wantStore)
			}

			starter, err := newJobService(svc, cfg)
			if err != nil || starter == nil {
				t.Fatalf("newJobService = %v, %v", starter, err)
			}

			_, err = starter.RedactLog(t.Context(), driftActor(), "job-unknown", validRedaction())
			if !errors.Is(err, tc.want) {
				t.Errorf("RedactLog = %v, want %v", err, tc.want)
			}
		})
	}
}

// artifactWiring returns the settings and the services of a server with one
// SQLite store, the namespace acme and the job service ports, with no blob
// store.
func artifactWiring(t *testing.T) (*settings, services) {
	t.Helper()

	st := openCollectionStore(t)
	created := time.Unix(0, 0).UTC()
	createCollectionNamespace(t, st, created)

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.jobStore = st.Jobs()
	cfg.inventoryReader = st
	cfg.runners = st.Runners()
	cfg.updateStore = st
	cfg.secretWrapper = wrapper
	cfg.authorizer = identity.AdminOnly{}
	cfg.now = func() time.Time { return created }

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: cfg.now, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	_, gates, err := newCollectionAndGateServices(cfg, namespaces)
	if err != nil || gates.svc == nil {
		t.Fatalf("gate service: %v, %v", gates.svc, err)
	}

	return cfg, services{
		namespaces:   namespaces,
		stacks:       nil,
		updates:      nil,
		secrets:      nil,
		workspaces:   nil,
		manualLocks:  nil,
		tokens:       nil,
		collections:  nil,
		placements:   nil,
		gates:        gates.svc,
		stateWrite:   gates,
		deleted:      nil,
		claimSweeper: nil,
		access:       nil,
		tempAdmins:   nil,
		issuer:       nil,
	}
}

// setArtifactBlobStore gives the settings a file blob store in a temporary
// directory. The test closes the store at its end.
func setArtifactBlobStore(t *testing.T, cfg *settings) {
	t.Helper()

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	cfg.blobStore = blobs
}
