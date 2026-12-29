package profile_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/pagetoken"
)

// deletedWire is the part of a deleted profile that the tests read.
type deletedWire struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DeletedAt  string `json:"deletedAt"`
	PurgeAfter string `json:"purgeAfter"`
}

// deletedListWire is the part of a page of deleted profiles that the tests
// read.
type deletedListWire struct {
	Profiles      []deletedWire `json:"profiles"`
	NextPageToken string        `json:"nextPageToken"`
}

func (f fixture) listDeleted(t *testing.T, query string) deletedListWire {
	t.Helper()

	got := f.do(t, get("reader", deletedBase+query))
	wantCode(t, "list deleted", got, http.StatusOK)

	var page deletedListWire
	if err := json.Unmarshal([]byte(got.body), &page); err != nil {
		t.Fatalf("decode deleted list: %v", err)
	}

	return page
}

func patchSettings(token, target, body string) request {
	return send(token, http.MethodPatch, target+"/settings", body).
		withHeader("Content-Type", "application/merge-patch+json")
}

func TestDeleteListRestoreAndRead(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "payments/aws-prod", minimalDoc)

	wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, "")), http.StatusNoContent)
	wantCode(t, "read deleted", f.do(t, get("reader", base+"/"+p.ID)), http.StatusNotFound)

	page := f.listDeleted(t, "")
	if len(page.Profiles) != 1 || page.Profiles[0].ID != p.ID || page.Profiles[0].Name != "payments/aws-prod" ||
		page.Profiles[0].DeletedAt == "" || page.Profiles[0].PurgeAfter <= page.Profiles[0].DeletedAt {
		t.Fatalf("deleted profiles = %+v, want %s with its window", page.Profiles, p.ID)
	}

	got := f.do(t, send("admin", http.MethodPost, base+"/"+p.ID+"/restore", ""))
	wantCode(t, "restore", got, http.StatusOK)

	if got.header.Get("ETag") != p.ETag {
		t.Errorf("restore ETag = %q, want %q", got.header.Get("ETag"), p.ETag)
	}

	wantCode(t, "read by name after restore",
		f.do(t, get("reader", base+"/"+url.PathEscape("payments/aws-prod"))), http.StatusOK)

	if left := f.listDeleted(t, ""); len(left.Profiles) != 0 {
		t.Errorf("deleted profiles after restore = %+v, want none", left.Profiles)
	}
}

// TestRestoreOfABlock restores a profile with an execution block. The answer to a
// caller without profile:open names the block and the action.
func TestRestoreOfABlock(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "exec", minimalDoc+"execution: { timeouts: { plan: 1h } }\n")
	wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, "")), http.StatusNoContent)

	got := f.do(t, send("manageonly", http.MethodPost, base+"/"+p.ID+"/restore", ""))
	wantCode(t, "restore without profile:open", got, http.StatusForbidden)

	for _, want := range []string{"profile.routing-change-needs-open", "execution", "profile:open"} {
		if !strings.Contains(got.body, want) {
			t.Errorf("body = %s, want %q in it", got.body, want)
		}
	}

	wantCode(t, "restore with profile:open",
		f.do(t, send("admin", http.MethodPost, base+"/"+p.ID+"/restore", "")), http.StatusOK)
}

// TestLifecycleAnswers is the hostile table of the HTTP layer for the delete,
// the restore and the settings: each refusal answers its status and its error
// code, and names what helps.
func TestLifecycleAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		send  func(t *testing.T, f fixture, id string) request
		code  int
		names []string
	}{
		{
			name: "a restore by an escaped name",
			send: func(*testing.T, fixture, string) request {
				return send("admin", http.MethodPost, base+"/"+url.PathEscape("payments/aws-prod")+"/restore", "")
			},
			code: http.StatusBadRequest, names: []string{"profile.invalid", "deleted-profiles"},
		},
		{
			name: "a restore by a plain slash",
			send: func(*testing.T, fixture, string) request {
				return send("admin", http.MethodPost, base+"/payments/aws-prod/restore", "")
			},
			code: http.StatusNotFound, names: nil,
		},
		{
			name: "a restore of an unknown ID",
			send: func(*testing.T, fixture, string) request {
				return send("admin", http.MethodPost, base+"/prf-unknown0000000000/restore", "")
			},
			code: http.StatusNotFound, names: []string{"profile.not-found"},
		},
		{
			name: "a restore onto a name in use",
			send: func(t *testing.T, f fixture, id string) request {
				t.Helper()
				f.create(t, "payments/aws-prod", minimalDoc)

				return send("admin", http.MethodPost, base+"/"+id+"/restore", "")
			},
			code: http.StatusConflict, names: []string{"profile.conflict", "is in use by profile prf-"},
		},
		{
			name: "a restore without profile:manage",
			send: func(_ *testing.T, _ fixture, id string) request {
				return send("writer", http.MethodPost, base+"/"+id+"/restore", "")
			},
			code: http.StatusForbidden, names: []string{"access.denied"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			p := f.create(t, "payments/aws-prod", minimalDoc)
			wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, "")), http.StatusNoContent)

			got := f.do(t, tc.send(t, f, p.ID))
			if got.code != tc.code {
				t.Fatalf("status = %d %s, want %d", got.code, got.body, tc.code)
			}

			for _, n := range tc.names {
				if !strings.Contains(got.body, n) {
					t.Errorf("body = %s, want it to name %q", got.body, n)
				}
			}
		})
	}
}

// TestSettingsAnswers is the hostile table of the HTTP layer for the
// settings, and the check that deletion protection stops a delete.
func TestSettingsAnswers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "payments/aws-prod", minimalDoc)
	escaped := base + "/" + url.PathEscape("payments/aws-prod")

	refusals := []struct {
		name string
		r    request
		code int
	}{
		{
			"an unknown field", patchSettings("admin", escaped, `{"deletionProtection": true, "x": 1}`),
			http.StatusBadRequest,
		},
		{
			"a value of another type", patchSettings("admin", escaped, `{"deletionProtection": "yes"}`),
			http.StatusBadRequest,
		},
		{"another media type", send("admin", http.MethodPatch, escaped+"/settings",
			`{"deletionProtection": true}`).withHeader("Content-Type", "text/plain"), http.StatusUnsupportedMediaType},
		{"no profile:manage", patchSettings("writer", escaped, `{"deletionProtection": true}`), http.StatusForbidden},
		{"a stale ETag", patchSettings("admin", escaped, `{"deletionProtection": true}`).
			withHeader("If-Match", `"`+p.ID+`.9"`), http.StatusPreconditionFailed},
		{
			"a plain slash", patchSettings("admin", base+"/payments/aws-prod", `{"deletionProtection": true}`),
			http.StatusNotFound,
		},
	}

	for _, tc := range refusals {
		wantCode(t, tc.name, f.do(t, tc.r), tc.code)
	}

	got := f.do(t, patchSettings("admin", escaped, `{"deletionProtection": true}`).withHeader("If-Match", p.ETag))
	if got.code != http.StatusOK || !strings.Contains(got.body, `"deletionProtection":true`) {
		t.Fatalf("PATCH settings = %d %s, want protection on", got.code, got.body)
	}

	read := f.do(t, get("reader", escaped+"/settings"))
	if read.code != http.StatusOK || !strings.Contains(read.body, `"deletionProtection":true`) ||
		read.header.Get("ETag") != p.ETag {
		t.Fatalf("GET settings = %d %s, want protection on with the ETag", read.code, read.body)
	}

	wantCode(t, "GET settings by a plain slash", f.do(t, get("reader", base+"/payments/aws-prod/settings")),
		http.StatusNotFound)

	del := f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, ""))
	if del.code != http.StatusConflict || !strings.Contains(del.body, "profile.deletion-protected") {
		t.Fatalf("delete with protection = %d %s, want 409 profile.deletion-protected", del.code, del.body)
	}

	wantCode(t, "turn protection off",
		f.do(t, patchSettings("admin", escaped, `{"deletionProtection": false}`)), http.StatusOK)
	wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, "")), http.StatusNoContent)
}

func TestDeletedListPages(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for _, name := range []string{"c", "a", "b"} {
		p := f.create(t, name, minimalDoc)
		wantCode(t, "delete "+name, f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, "")),
			http.StatusNoContent)
	}

	var names []string

	query := "?pageSize=2"

	for range 3 {
		page := f.listDeleted(t, query)
		for _, p := range page.Profiles {
			names = append(names, p.Name)
		}

		if page.NextPageToken == "" {
			break
		}

		query = "?pageSize=2&pageToken=" + url.QueryEscape(page.NextPageToken)
	}

	if strings.Join(names, ",") != "a,b,c" {
		t.Errorf("deleted names = %v, want a, b and c", names)
	}

	wantCode(t, "a forged page token", f.do(t, get("reader", deletedBase+"?pageToken=forged")), http.StatusBadRequest)

	// A token with the fingerprint of this query and a cursor that is not a
	// name and an ID: only the checks of the cursor refuse it.
	for _, cursor := range []struct{ name, id string }{{"a", "not an id"}, {"A B", "prf-a"}} {
		token, err := pagetoken.Encode(struct {
			Name        string `json:"n"`
			ID          string `json:"i"`
			Fingerprint string `json:"f"`
		}{cursor.name, cursor.id, "deleted\x00acme"})
		if err != nil {
			t.Fatal(err)
		}

		wantCode(t, "a page token with the cursor "+cursor.name+" "+cursor.id,
			f.do(t, get("reader", deletedBase+"?pageToken="+url.QueryEscape(token))), http.StatusBadRequest)
	}
	wantCode(t, "a page size of 0", f.do(t, get("reader", deletedBase+"?pageSize=0")), http.StatusBadRequest)
	wantCode(t, "a page size of 501", f.do(t, get("reader", deletedBase+"?pageSize=501")), http.StatusBadRequest)
	wantCode(t, "a page size of 500", f.do(t, get("reader", deletedBase+"?pageSize=500")), http.StatusOK)
}
