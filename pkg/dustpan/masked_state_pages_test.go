package dustpan_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/errcode"
)

const maskedPageSecret = "hidden-page-value"

// The cursor must continue the original version even if another apply
// finishes before the reader asks for the last page.
func TestMaskedStatePagesAcrossWrites(t *testing.T) {
	t.Parallel()
	t.Run("OpenTofu", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.createNamespace(t, "acme", installationName)
		seedTofuPlacement(t, f)
		checkMaskedPages(t, f, "opentofu:acme/pages", "/outputs/o%03d/value", func(serial int) {
			writePagedState(t, f, serial)
		})
	})
	t.Run("Pulumi", func(t *testing.T) {
		t.Parallel()
		env := setupJobTokenStateGate(t)
		env.bindJobToStack(t)
		checkMaskedPages(t, env.f, "pulumi:acme/web/prod", "/resources/0/outputs/o%03d", func(serial int) {
			env.saveStackVersion(t, pagedDeployment(serial))
		})
	})
}

func pagedDeployment(serial int) string {
	var b strings.Builder
	b.WriteString(
		`{"version":3,"deployment":{"manifest":{},"resources":[{"urn":"urn:pulumi:prod::web::pulumi:pulumi:Stack::web-prod","type":"pulumi:pulumi:Stack","outputs":{`,
	)
	for i := range 201 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(
			&b,
			`"o%03d":{"4dabf18193072939515e22adb298388d":"1b47061264138c4ac30d75fd1eb44270","ciphertext":"%s-%d-%d"}`,
			i,
			maskedPageSecret,
			serial,
			i,
		)
	}
	b.WriteString(`}}]}}`)
	return b.String()
}

func checkMaskedPages(t *testing.T, f fixture, ref, pattern string, write func(int)) {
	t.Helper()
	write(1)
	path := "/api/dustpan/v1/units/" + url.PathEscape(ref) + "/state"
	first := getMaskedPage(t, f, path)
	if first.Unit != ref || first.Version == "" || len(first.Markers) != 200 || first.NextCursor == "" {
		t.Fatal("expected 200 markers, a version and a continuation cursor")
	}

	write(2)
	current := getMaskedPage(t, f, path)
	if current.Version == first.Version {
		t.Fatal("second write did not advance the state")
	}
	next := path + "?cursor=" + url.QueryEscape(first.NextCursor)
	checkChangedVersion(t, f, next)
	checkChangedVersion(t, f, next+"&version="+url.QueryEscape(current.Version))

	last := getMaskedPage(t, f, next+"&version="+url.QueryEscape(first.Version))
	if last.Unit != ref || last.Version != first.Version || len(last.Markers) != 1 || last.NextCursor != "" {
		t.Fatal("expected one final marker on the original version")
	}
	checkPagePaths(t, first, pattern, 0)
	checkPagePaths(t, last, pattern, 200)
}

func checkChangedVersion(t *testing.T, f fixture, path string) {
	t.Helper()
	status, body := tofuDoPath(t, f, http.MethodGet, path, "")
	var result struct {
		ErrorCode string `json:"errorCode"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusBadRequest || result.ErrorCode != errcode.StateBadPath ||
		strings.Contains(body, maskedPageSecret) {
		t.Fatalf("cursor on a different version returned %d, want 400 state.bad-path without secret values", status)
	}
}

func checkPagePaths(t *testing.T, page apidesc.UnitStatePage, pattern string, offset int) {
	t.Helper()
	if len(page.Markers) != len(page.ValuePaths) {
		t.Fatal("marker and value path counts differ")
	}
	for i, marker := range page.Markers {
		want := fmt.Sprintf(pattern, offset+i)
		if !marker.Secret || marker.Path != want || page.ValuePaths[i] != want {
			t.Fatalf("missing masked value at %s", want)
		}
	}
}

func getMaskedPage(t *testing.T, f fixture, path string) apidesc.UnitStatePage {
	t.Helper()
	status, body := tofuDoPath(t, f, http.MethodGet, path, "")
	if status != http.StatusOK || strings.Contains(body, maskedPageSecret) {
		t.Fatalf("masked read returned %d, want 200 without secret values", status)
	}
	var page apidesc.UnitStatePage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func writePagedState(t *testing.T, f fixture, serial int) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, `{"version":4,"terraform_version":"1.11.0","serial":%d,"lineage":"pages","outputs":{`, serial)
	for i := range 201 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"o%03d":{"value":"%s-%d-%d","type":"string","sensitive":true}`, i, maskedPageSecret, serial, i)
	}
	b.WriteString(`},"resources":[]}`)
	const path = "/tofu/state/acme/pages"
	const lock = `{"ID":"pages"}`
	for _, req := range []struct{ method, path, body string }{
		{"LOCK", path, lock},
		{http.MethodPost, path + "?ID=pages", b.String()},
		{"UNLOCK", path, lock},
	} {
		if status, _ := tofuDoPath(t, f, req.method, req.path, req.body); status != http.StatusOK {
			t.Fatalf("%s serial %d returned %d", req.method, serial, status)
		}
	}
}
