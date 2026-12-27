package backup_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// registryEntries returns one entry for each size, each with its own hash.
func registryEntries(sizes ...int64) []backup.RegistryFileEntry {
	out := make([]backup.RegistryFileEntry, 0, len(sizes))

	for i, size := range sizes {
		out = append(out, backup.RegistryFileEntry{
			SHA256: fmt.Sprintf("%064x", i+1), Size: size, Release: fmt.Sprintf("rel%d", i), Version: "1.0.0",
		})
	}

	return out
}

// largeNamespace returns the sizes of 8 files of the largest size: more bytes
// than a server holds in memory for one namespace.
func largeNamespace(extra ...int64) []int64 {
	return append(slices.Repeat([]int64{backup.MaxRegistryFileBytes}, 8), extra...)
}

// TestCheckRegistryFileLimits sends the hostile sizes at the check of the
// service layer, as if the collector of the store did not check.
func TestCheckRegistryFileLimits(t *testing.T) {
	t.Parallel()

	file := backup.MaxRegistryFileBytes

	tests := []struct {
		name  string
		sizes []int64
		want  error
	}{
		{name: "no file", sizes: nil, want: nil},
		{name: "one byte under the file limit", sizes: []int64{file - 1}, want: nil},
		{name: "exactly the file limit", sizes: []int64{file}, want: nil},
		{name: "one byte over the file limit", sizes: []int64{file + 1}, want: backup.ErrRegistryFilesTooLarge},
		{name: "the largest int64", sizes: []int64{math.MaxInt64}, want: backup.ErrRegistryFilesTooLarge},
		{name: "a negative size", sizes: []int64{-1}, want: backup.ErrCorrupt},
		{name: "a large namespace", sizes: largeNamespace(1), want: nil},
		{
			name: "the largest int64 after a large namespace", sizes: largeNamespace(math.MaxInt64),
			want: backup.ErrRegistryFilesTooLarge,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := backup.CheckRegistryFileLimits(
				map[string][]backup.RegistryFileEntry{"ns-a": registryEntries(tt.sizes...)},
			)
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("CheckRegistryFileLimits = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestRegistryFilesTooLargeErrorText checks the text of the refusal: strict
// STE, the release, the version, the size and the limit. It names no action that no
// route offers.
func TestRegistryFilesTooLargeErrorText(t *testing.T) {
	t.Parallel()

	file := backup.CheckRegistryFile("net", "1.0.0", backup.MaxRegistryFileBytes+1)

	var refused *backup.RegistryFilesTooLargeError
	if file == nil || !errors.As(file, &refused) {
		t.Fatalf("file refusal = %v, want a file limit error", file)
	}

	for _, want := range []string{
		`release "net" version "1.0.0"`, strconv.FormatInt(backup.MaxRegistryFileBytes+1, 10),
		strconv.FormatInt(backup.MaxRegistryFileBytes, 10), "wrote no manifest",
	} {
		if !strings.Contains(file.Error(), want) {
			t.Fatalf("file refusal text = %q, want %q", file.Error(), want)
		}
	}

	if strings.Contains(file.Error(), "Remove") {
		t.Fatalf("file refusal text = %q, want no order to remove a release: no route removes one", file.Error())
	}
}

// TestBackupRefusesRegistryFilesAboveTheLimit runs a backup whose exporter
// reports a file above the limit of a restore. The service refuses before the
// first copy and before the manifest, so no manifest exists that a restore
// refuses.
func TestBackupRefusesRegistryFilesAboveTheLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		sizes   []int64
		refused bool
	}{
		{name: "exactly the file limit", sizes: []int64{backup.MaxRegistryFileBytes}, refused: false},
		{name: "one byte over the file limit", sizes: []int64{backup.MaxRegistryFileBytes + 1}, refused: true},
		{name: "a large namespace", sizes: largeNamespace(), refused: false},
		{
			name:  "one byte over the file limit in a large namespace",
			sizes: largeNamespace(backup.MaxRegistryFileBytes + 1), refused: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const id = backup.ID("bkp-registry-limit")

			// The summary holds a blob that the source stores, so that a
			// backup that copies before it checks the limits leaves a key
			// in the target.
			data := []byte("registry file bytes")
			ref := blobRef("namespaces/ns-aaaaaaaaaaaaaaaaaaaa/registry/files/f1", data)

			sum := testSummary(ref)
			sum.RegistryFiles = map[string][]backup.RegistryFileEntry{
				"ns-aaaaaaaaaaaaaaaaaaaa": registryEntries(tc.sizes...),
			}

			fix := newUnverifiedFixture(t, &stubExporter{sum: sum, data: []byte("{}"), err: nil}, 0)
			fix.source.storeObject(t, ref.Key, data)

			_, runErr := fix.service.Run(t.Context(), id)

			if !tc.refused {
				if runErr != nil && errors.Is(runErr, backup.ErrRegistryFilesTooLarge) {
					t.Fatalf("run = %v, want no registry file refusal", runErr)
				}

				return
			}

			checkRegistryRefusal(t, fix, id, runErr)
		})
	}
}

// checkRegistryRefusal proves that a refused backup failed, named the cause in
// its row and the log, and wrote no manifest.
func checkRegistryRefusal(t *testing.T, fix *unverifiedFixture, id backup.ID, runErr error) {
	t.Helper()

	if !errors.Is(runErr, backup.ErrFailed) {
		t.Fatalf("run = %v, want ErrFailed", runErr)
	}

	row := mustGetRecord(t, fix.registry, id)
	for _, want := range []string{"above the limit", "wrote no manifest"} {
		if !strings.Contains(row.Error, want) {
			t.Fatalf("backup error = %q, want %q", row.Error, want)
		}
	}

	if fix.target.has(manifestKeyOf(id)) {
		t.Fatal("a refused backup wrote a manifest")
	}

	blobs, listErr := fix.target.list(t.Context(), "blobs/")
	if listErr != nil {
		t.Fatalf("list target blobs: %v", listErr)
	}

	if len(blobs) != 0 {
		t.Fatalf("a refused backup copied %d blobs to the target, want 0", len(blobs))
	}

	if !strings.Contains(fix.logs.String(), "backup refused") {
		t.Fatalf("the log lacks the refusal:\n%s", fix.logs.String())
	}
}
