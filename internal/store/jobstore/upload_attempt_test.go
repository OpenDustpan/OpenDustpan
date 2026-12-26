package jobstore_test

import (
	"context"
	"errors"
	"fmt"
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
	}{
		"fence":              {namespace.ErrFenced, namespace.ErrFenced},
		"namespace":          {namespace.ErrNotFound, namespace.ErrNotFound},
		"workspace":          {workspace.ErrNotFound, workspace.ErrNotFound},
		"invalid":            {jobstore.ErrInvalidUpload, jobstore.ErrInvalidUpload},
		"missing":            {jobstore.ErrUploadMissing, jobstore.ErrUploadMissing},
		"taken":              {jobstore.ErrUploadTaken, jobstore.ErrUploadTaken},
		"maintenance":        {maintenance.ErrInMaintenance, maintenance.ErrInMaintenance},
		"installation state": {maintenance.ErrUnavailable, maintenance.ErrUnavailable},
		"old binary":         {minimum, minimum},
		"canceled":           {context.Canceled, context.Canceled},
		"deadline":           {context.DeadlineExceeded, context.DeadlineExceeded},
		"slow database":      {storeerr.New(storeerr.Busy, errDriver), namespace.ErrUnavailable},
		"no connection":      {storeerr.New(storeerr.ConnectionFailed, errDriver), namespace.ErrUnreachable},
		"other":              {errDriver, jobstore.ErrUploadStore},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := jobstore.UploadError(fmt.Errorf("driver-canary: %w", errors.Join(tc.err, errDriver)))
			if !errors.Is(got, tc.want) || errors.Is(got, errDriver) {
				t.Fatalf("UploadError = %v, want %v", got, tc.want)
			}

			if name == "no connection" && !errors.Is(got, namespace.ErrUnavailable) {
				t.Errorf("UploadError = %v, want it to wrap ErrUnavailable", got)
			}

			if name == "slow database" && errors.Is(got, namespace.ErrUnreachable) {
				t.Errorf("UploadError = %v, want no ErrUnreachable", got)
			}
		})
	}

	if err := jobstore.UploadError(nil); err != nil {
		t.Errorf("UploadError(nil) = %v", err)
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
