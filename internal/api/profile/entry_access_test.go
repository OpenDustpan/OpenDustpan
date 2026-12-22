package profile_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// accessWire is one entry of a revision.
type accessWire struct {
	Path   string `json:"path"`
	ID     string `json:"id"`
	Access string `json:"access"`
}

// blockWire is one login block of a revision.
type blockWire struct {
	Name string `json:"name"`
	ID   string `json:"id"`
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
