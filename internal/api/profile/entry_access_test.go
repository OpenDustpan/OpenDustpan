package profile_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// accessWire is one entry of a revision.
type accessWire struct {
	Path   string `json:"path"`
	ID     string `json:"id"`
	Access string `json:"access"`

	Previews *bool `json:"allowUntrustedPreviews"`
	Applies  *bool `json:"allowReviewUnitApplies"`
}

// blockWire is one login block of a revision.
type blockWire struct {
	Name string `json:"name"`
	ID   string `json:"id"`

	Previews *bool `json:"allowUntrustedPreviews"`
}

// warningWire is one warning about a revision.
type warningWire struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// TestReadShowsAccessAndIDs reads the access and the IDs of a revision.
func TestReadShowsAccessAndIDs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	created := f.create(t, "access", "schemaVersion: 1\nproviders:\n  p: { use: login/x }\nvalues:\n"+
		"  r: { $secret: x, $access: read }\n  w: { $secret: x, $access: write }\n  d: { $secret: x }\n  plain: 1\n")

	got := f.do(t, get("reader", base+"/"+created.ID+"/revisions/latest"))
	wantCode(t, "read", got, http.StatusOK)

	var body struct {
		Entries     []accessWire `json:"entries"`
		LoginBlocks []blockWire  `json:"loginBlocks"`
	}

	if err := json.Unmarshal([]byte(got.body), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	want := map[string]string{"r": "read", "w": "write", "d": "read+write (default)", "plain": ""}
	for _, e := range body.Entries {
		if e.Access != want[e.Path] || (e.ID == "") != (e.Path == "plain") {
			t.Errorf("entry %+v, want the access %q, and an ID only for an entry map", e, want[e.Path])
		}
	}

	if len(body.Entries) != len(want) || len(body.LoginBlocks) != 1 || body.LoginBlocks[0].Name != "p" ||
		body.LoginBlocks[0].ID == "" {
		t.Errorf("body = %s", got.body)
	}
}

// TestBadAccessAnswers400 saves an access on a plain value.
func TestBadAccessAnswers400(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	got := f.do(t, send("writer", http.MethodPost, base, jsonString(t, map[string]string{
		"name": "bad", "document": "schemaVersion: 1\nvalues:\n  a: { $value: 1, $access: read }\n",
	})))
	wantCode(t, "create", got, http.StatusBadRequest)
}

// TestReadShowsFlagsAndWarnings reads a flag of each kind and the warning about the
// default access.
func TestReadShowsFlagsAndWarnings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	created := f.createAs(t, "admin", "flags", "schemaVersion: 1\nproviders:\n"+
		"  p: { use: login/x, allowUntrustedPreviews: true }\nvalues:\n"+
		"  r: { $secret: x, $access: read, $allowUntrustedPreviews: true }\n"+
		"  w: { $secret: x, $access: write, $allowReviewUnitApplies: true }\n  d: { $secret: x }\n")

	got := f.do(t, get("reader", base+"/"+created.ID+"/revisions/latest"))
	wantCode(t, "read", got, http.StatusOK)

	var body struct {
		Entries     []accessWire  `json:"entries"`
		LoginBlocks []blockWire   `json:"loginBlocks"`
		Warnings    []warningWire `json:"warnings"`
	}

	if err := json.Unmarshal([]byte(got.body), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	for _, e := range body.Entries {
		if e.Previews == nil || e.Applies == nil || *e.Previews != (e.Path == "r") || *e.Applies != (e.Path == "w") {
			t.Errorf("flags of %s are wrong in %s", e.Path, got.body)
		}
	}

	if len(body.LoginBlocks) != 1 || body.LoginBlocks[0].Previews == nil || !*body.LoginBlocks[0].Previews {
		t.Errorf("the login block shows no flag: %s", got.body)
	}

	if len(body.Warnings) != 1 || body.Warnings[0].Code != "default-access" ||
		body.Warnings[0].Message != "1 entry has no access. Plans receive it." {
		t.Errorf("warnings = %+v", body.Warnings)
	}
}

// TestFlagNeedsManage creates a flag as a caller without profile:manage.
func TestFlagNeedsManage(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	got := f.do(t, send("writer", http.MethodPost, base, jsonString(t, map[string]string{
		"name": "flag", "document": "schemaVersion: 1\nvalues:\n" +
			"  a: { $secret: x, $access: read, $allowUntrustedPreviews: true }\n",
	})))
	wantCode(t, "create", got, http.StatusForbidden)

	if !strings.Contains(got.body, "profile.flag-change-needs-manage") || !strings.Contains(got.body, "values.a") {
		t.Errorf("body = %s", got.body)
	}
}
