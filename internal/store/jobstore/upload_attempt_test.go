package jobstore_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/internal/uploadstage"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var errDriver = errors.New("driver-canary")

// TestUploadErrorKeepsTheRefusal checks that a caller can tell each refusal
// apart and that no driver text passes.
func TestUploadErrorKeepsTheRefusal(t *testing.T) {
	t.Parallel()

	minimum := &schema.MinimumError{SchemaMinimum: "2.0.0", BinaryVersion: "1.0.0"}

	for name, tc := range map[string]struct {
		err, want error
		kept      bool // The cause stays in the chain for the log.
	}{
		"fence":              {namespace.ErrFenced, namespace.ErrFenced, false},
		"namespace":          {namespace.ErrNotFound, namespace.ErrNotFound, false},
		"workspace":          {workspace.ErrNotFound, workspace.ErrNotFound, false},
		"invalid":            {jobstore.ErrInvalidUpload, jobstore.ErrInvalidUpload, false},
		"missing":            {jobstore.ErrUploadMissing, jobstore.ErrUploadMissing, false},
		"taken":              {jobstore.ErrUploadTaken, jobstore.ErrUploadTaken, false},
		"maintenance":        {maintenance.ErrInMaintenance, maintenance.ErrInMaintenance, false},
		"installation state": {maintenance.ErrUnavailable, maintenance.ErrUnavailable, false},
		"old binary":         {minimum, minimum, false},
		"canceled":           {context.Canceled, context.Canceled, false},
		"deadline":           {context.DeadlineExceeded, context.DeadlineExceeded, false},
		"slow database":      {storeerr.New(storeerr.Busy, errDriver), namespace.ErrUnavailable, true},
		"no connection":      {storeerr.New(storeerr.ConnectionFailed, errDriver), namespace.ErrUnreachable, true},
		"other":              {errDriver, jobstore.ErrUploadStore, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := jobstore.UploadError(fmt.Errorf("driver-canary: %w", errors.Join(tc.err, errDriver)))
			if !errors.Is(got, tc.want) || strings.Contains(got.Error(), errDriver.Error()) {
				t.Fatalf("UploadError = %v, want %v", got, tc.want)
			}

			if tc.kept != errors.Is(got, errDriver) {
				t.Errorf("UploadError keeps the cause: %t, want %t", !tc.kept, tc.kept)
			}
		})
	}

	if err := jobstore.UploadError(nil); err != nil {
		t.Errorf("UploadError(nil) = %v", err)
	}
}

// TestUploadErrorTellsSlowFromUnreachable checks that background work can wait
// for a database that it cannot reach, and count a slow one as a failure. Neither
// is a fault of the store.
func TestUploadErrorTellsSlowFromUnreachable(t *testing.T) {
	t.Parallel()

	lost := jobstore.UploadError(storeerr.New(storeerr.ConnectionFailed, errDriver))
	if !errors.Is(lost, namespace.ErrUnavailable) || !errors.Is(lost, namespace.ErrUnreachable) {
		t.Errorf("lost connection = %v, want ErrUnavailable and ErrUnreachable", lost)
	}

	slow := jobstore.UploadError(storeerr.New(storeerr.Busy, errDriver))
	if !errors.Is(slow, namespace.ErrUnavailable) || errors.Is(slow, namespace.ErrUnreachable) {
		t.Errorf("slow database = %v, want ErrUnavailable only", slow)
	}

	if errors.Is(lost, jobstore.ErrUploadStore) || errors.Is(slow, jobstore.ErrUploadStore) {
		t.Errorf("lost connection = %v, slow database = %v, want no ErrUploadStore", lost, slow)
	}
}

// TestUploadAttemptTakesTheStagedKeys checks that the store accepts the ID and
// the keys that the staging package makes. The two packages build them apart.
func TestUploadAttemptTakesTheStagedKeys(t *testing.T) {
	t.Parallel()

	files, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := files.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	var ns namespace.Namespace

	ns.Name, ns.ID = "acme", namespace.NewID()
	unit := history.Unit{Namespace: ns.Name, Tool: "opentofu", ID: "ws-example"}

	staged, err := uploadstage.NewAttempt(files, ns, unit)
	if err != nil {
		t.Fatal(err)
	}

	a := jobstore.UploadAttempt{
		Owner: jobstore.UploadOwner{
			NamespaceID: ns.ID, WorkspaceID: workspace.ID(unit.ID), AttemptID: staged.Ref().Item,
		},
		DisplayKey:  staged.DisplayKey(),
		ApplyKey:    staged.ApplyKey(),
		CreatedAtMs: 1,
	}
	if !a.Valid() {
		t.Fatalf("staged attempt %+v is not valid", a)
	}

	a.DisplayKey, a.ApplyKey = a.ApplyKey, a.DisplayKey
	if a.Valid() {
		t.Error("swapped keys are valid")
	}

	a.DisplayKey, a.ApplyKey = blob.Key(""), blob.Key("")
	if a.Valid() {
		t.Error("empty keys are valid")
	}
}
