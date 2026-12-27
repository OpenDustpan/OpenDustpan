package pulumi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// featuresExport is the export answer without its deployment.
type featuresExport struct {
	Features []string `json:"features"`
	Version  int      `json:"version"`
}

// checkFeatures fails when the export at path does not name version and
// features.
func checkFeatures(t *testing.T, f updateFixture, path string, version int, features ...string) {
	t.Helper()

	status, body := f.doUpdate(t, accessRequest(http.MethodGet, path, ""))
	if status != http.StatusOK {
		t.Fatalf("%s answers %d, want %d (%s)", path, status, http.StatusOK, body)
	}

	var got featuresExport
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode the export: %v (%s)", err, body)
	}

	if got.Version != version || !slices.Equal(got.Features, features) {
		t.Fatalf("%s gives version %d with %q, want %d with %q", path, got.Version, got.Features, version, features)
	}

	if len(features) == 0 && strings.Contains(body, `"features"`) {
		t.Fatalf("%s holds an empty list of features: %s", path, body)
	}
}

const featuresExportPath = "/api/stacks/acme/web/prod/export"

// sendOK sends req and fails when the answer is not 200.
func sendOK(t *testing.T, f updateFixture, req updateRequest) {
	t.Helper()

	if status, body := f.doUpdate(t, req); status != http.StatusOK {
		t.Fatalf("%s answers %d, want %d (%s)", req.Target, status, http.StatusOK, body)
	}
}

// TestCapabilitiesNameTheSchemaVersion checks the answer that lets the CLI save
// format version 4 with its features.
func TestCapabilitiesNameTheSchemaVersion(t *testing.T) {
	t.Parallel()

	status, body := newUpdateFixture(t, allowAll()).doUpdate(t, accessRequest(http.MethodGet, "/api/capabilities", ""))

	const want = `{"capability":"deployment-schema-version","version":1,"configuration":{"version":4}}`
	if status != http.StatusOK || !strings.Contains(body, want) {
		t.Fatalf("capabilities answers %d %s, want %s in it", status, body, want)
	}
}

// TestExportNamesTheFeaturesOfAFullSave checks a save without the delta
// capability.
func TestExportNamesTheFeaturesOfAFullSave(t *testing.T) {
	t.Parallel()

	f := newUpdateFixture(t, allowAll())
	paths, lease := verbatimPaths(t, f)

	sendOK(t, f, leaseRequest(http.MethodPatch, paths.Checkpoint, lease,
		`{"isInvalid":false,"version":4,"features":["taint"],"deployment":{"resources":[]}}`))
	checkFeatures(t, f, featuresExportPath, 4, "taint")

	sendOK(t, f, leaseRequest(http.MethodPatch, paths.Checkpoint, lease,
		`{"isInvalid":false,"version":3,"deployment":{"resources":[],"metadata":{}}}`))
	checkFeatures(t, f, featuresExportPath, 3)

	// The last member wins, as in a sequenced save.
	sendOK(t, f, leaseRequest(http.MethodPatch, paths.Checkpoint, lease,
		`{"version":4,"features":["taint"],"Features":["views"],"deployment":{"resources":[]}}`))
	checkFeatures(t, f, featuresExportPath, 4, "views")
}

// TestExportNamesTheFeaturesOfAnEnvelope checks a save with the delta
// capability: the features are in the envelope that the CLI sends, and an edit
// of its text changes them.
func TestExportNamesTheFeaturesOfAnEnvelope(t *testing.T) {
	t.Parallel()

	f := newUpdateFixture(t, allowAll())
	paths, lease := verbatimPaths(t, f)

	const first = `{"version":4,"features":["taint"],"deployment":{"resources":[]}}`

	second := strings.Replace(first, "taint", "views", 1)
	at := strings.Index(first, "taint")

	sendOK(t, f, leaseRequest(http.MethodPatch, paths.Verbatim, lease,
		`{"version":4,"untypedDeployment":`+first+`,"sequenceNumber":1}`))
	checkFeatures(t, f, featuresExportPath, 4, "taint")

	sendOK(t, f, leaseRequest(http.MethodPatch, paths.Delta, lease, fmt.Sprintf(
		`{"version":4,"checkpointHash":%q,"sequenceNumber":2,"deploymentDelta":[%s]}`,
		deltaHash(second), deltaEditJSON(at, at+len("taint"), "views"),
	)))
	checkFeatures(t, f, featuresExportPath, 4, "views")
}

// TestImportKeepsTheFeatures checks that an import keeps the features, also one
// that no CLI knows, that a restore copies them, and that an export of one
// version names those of that version.
func TestImportKeepsTheFeatures(t *testing.T) {
	t.Parallel()

	f := newUpdateFixture(t, allowAll())
	importPath := "/api/stacks/acme/web/prod/import"

	sendOK(t, f, accessRequest(http.MethodPost, importPath,
		`{"version":4,"features":["taint","x-unknown"],"deployment":{"resources":[]}}`))
	checkFeatures(t, f, featuresExportPath, 4, "taint", "x-unknown")

	sendOK(t, f, accessRequest(http.MethodPost, importPath, `{"version":3,"deployment":{"resources":[]}}`))
	checkFeatures(t, f, featuresExportPath, 3)
	checkFeatures(t, f, featuresExportPath+"/1", 4, "taint", "x-unknown")

	sendOK(t, f, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/restore/1", ""))
	checkFeatures(t, f, featuresExportPath, 4, "taint", "x-unknown")
}

// TestSavesRefuseABadListOfFeatures checks that a list that breaks a rule is
// refused by each form of a save, and changes nothing.
func TestSavesRefuseABadListOfFeatures(t *testing.T) {
	t.Parallel()

	many := `["a"` + strings.Repeat(`,"a"`, 64) + `]`
	long := `["` + strings.Repeat("a", 129) + `"]`

	for name, features := range map[string]string{
		"too many":                        many,
		"too long":                        long,
		"an empty name":                   `[""]`,
		"a null entry":                    `[null]`,
		"a null after a name":             `["a",null]`,
		"a second list with a null entry": `["a"],"Features":[null]`,
		"a number":                        `[1]`,
		"a string":                        `"taint"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUpdateFixture(t, allowAll())
			paths, lease := verbatimPaths(t, f)
			envelope := `{"version":4,"features":` + features + `,"deployment":{"resources":[]}}`

			sendOK(
				t,
				f,
				leaseRequest(http.MethodPatch, paths.Checkpoint, lease, `{"version":3,"deployment":{"resources":[]}}`),
			)

			for _, req := range []updateRequest{
				leaseRequest(http.MethodPatch, paths.Checkpoint, lease, envelope),
				leaseRequest(http.MethodPatch, paths.Verbatim, lease,
					`{"version":4,"untypedDeployment":`+envelope+`,"sequenceNumber":1}`),
				accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/import", envelope),
			} {
				if status, body := f.doUpdate(
					t,
					req,
				); status != http.StatusBadRequest ||
					!strings.Contains(body, "feature") {
					t.Errorf(
						"%s answers %d, want %d with the reason (%s)",
						req.Target,
						status,
						http.StatusBadRequest,
						body,
					)
				}
			}

			checkFeatures(t, f, featuresExportPath, 3)
		})
	}
}
