package settings_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// timingBody is the body of a write of the defaults of a collection.
func timingBody(value string, allow bool) string {
	return fmt.Sprintf(`{"applyTiming":{"value":%q,"allowOverride":%t}}`, value, allow)
}

// putCollection writes the defaults of the collection at version.
func (r *rig) putCollection(t *testing.T, body, version string) *httptest.ResponseRecorder {
	t.Helper()

	return r.call(t, http.MethodPut, collectionPath, body, ifMatch(version))
}

// TestCollectionDefaults checks the answers of a write and of a read, and the effective
// value of a unit in the collection.
func TestCollectionDefaults(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	first := r.call(t, http.MethodGet, collectionPath, "", nil)
	wantStatus(t, first, http.StatusOK, "")

	if first.Header().Get("ETag") != `"0"` || !strings.Contains(first.Body.String(),
		`"effective":{"applyTiming":{"value":"post-merge","origin":"built-in-default"}}`) {
		t.Fatalf("first read = %q %s, want version 0 and the built-in value", first.Header().Get("ETag"), first.Body)
	}

	stored := r.putCollection(t, timingBody("post-merge", false), `"0"`)
	wantStatus(t, stored, http.StatusOK, "")

	written := stored.Body.String()

	read := r.call(t, http.MethodGet, collectionPath, "", nil)
	if read.Header().Get("ETag") != `"1"` || read.Body.String() != written {
		t.Fatalf("read = %q %s, want the answer of the write %s", read.Header().Get("ETag"), read.Body, written)
	}

	for _, part := range []string{
		`"namespace":"acme"`, `"collectionID":"col-1"`, `"collection":"payments"`, `"version":1`,
		`"applyTiming":{"value":"post-merge","allowOverride":false}`,
		`"effective":{"applyTiming":{"value":"post-merge","origin":"collection-default"}}`,
	} {
		if !strings.Contains(written, part) {
			t.Errorf("answer = %s, want %s", written, part)
		}
	}

	got := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil)).Effective["applyTiming"]
	if got.Value != "post-merge" || got.Origin != string(unitsettings.OriginCollectionDefault) {
		t.Fatalf("effective apply timing of a unit = %+v, want the one of the collection", got)
	}
}

// TestCollectionDefaultsRefusals sends a bad body, a bad version and a timing that has no
// effect. No refused write changes the store.
func TestCollectionDefaultsRefusals(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	for name, body := range map[string]string{
		"no field":           `{}`,
		"no allowOverride":   `{"applyTiming":{"value":"post-merge"}}`,
		"null allowOverride": `{"applyTiming":{"value":"post-merge","allowOverride":null}}`,
		"no value":           `{"applyTiming":{"allowOverride":true}}`,
		"null timing":        `{"applyTiming":null}`,
		"unknown value":      timingBody("later", true),
		"forbid of nothing":  timingBody("", false),
	} {
		t.Log(name)
		wantStatus(t, r.putCollection(t, body, `"0"`), http.StatusBadRequest, errcode.UnitSettingsInvalid)
	}

	wantStatus(
		t,
		r.putCollection(t, `{"pool":"","applyTiming":{"value":"","allowOverride":true}}`, `"0"`),
		http.StatusBadRequest,
		errcode.RequestBodyInvalid,
	)
	wantStatus(
		t,
		r.putCollection(t, timingBody("pre-merge", true), `"0"`),
		http.StatusUnprocessableEntity,
		errcode.UnitSettingsApplyTimingUnavailable,
	)
	wantStatus(
		t,
		r.putCollection(t, timingBody("post-merge", true), `"4"`),
		http.StatusPreconditionFailed,
		errcode.RequestPreconditionFailed,
	)
	wantStatus(t, r.call(t, http.MethodPut, collectionPath, timingBody("post-merge", true), nil),
		http.StatusPreconditionRequired, errcode.RequestPreconditionRequired)

	if n := r.store.written(); n != 0 {
		t.Fatalf("the store wrote %d times, want 0", n)
	}
}

// TestCollectionTimingAgainstTheOtherLevels checks both refusals of an override: the
// namespace against the collection, and the collection against a unit.
func TestCollectionTimingAgainstTheOtherLevels(t *testing.T) {
	t.Parallel()

	able := rigOptions{
		withoutReplayRecords: false,
		serviceAuthorizer:    nil,
		preMergeApply:        true,
		collection:           nil,
		withoutCollections:   false,
		withoutConnections:   false,
	}

	r := newRigFull(t, suggester{err: nil}, able, fullAccess()...)
	wantStatus(t, r.putCollection(t, timingBody("post-merge", false), `"0"`), http.StatusOK, "")

	refused := r.call(t, http.MethodPut, settingsPath, `{"applyTiming":"pre-merge"}`, ifMatch(`"0"`))
	wantStatus(t, refused, http.StatusConflict, errcode.UnitSettingsApplyTimingForbidden)

	if !strings.Contains(refused.Body.String(), "collection-default") {
		t.Fatalf("refusal = %s, want the level that forbids", refused.Body)
	}

	r = newRigFull(t, suggester{err: nil}, able, fullAccess()...)
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath,
		`{"pool":"","applyTiming":{"value":"post-merge","allowOverride":false}}`, ifMatch(`"0"`)), http.StatusOK, "")

	refused = r.putCollection(t, timingBody("pre-merge", true), `"0"`)
	wantStatus(t, refused, http.StatusConflict, errcode.UnitSettingsApplyTimingForbidden)

	if !strings.Contains(refused.Body.String(), "namespace-default") {
		t.Fatalf("refusal = %s, want the level that forbids", refused.Body)
	}
}

// TestCollectionPathFailsClosed asks for collections that the caller must not get. The
// caller holds each action on the live collection, so each 404 comes from the resolver.
func TestCollectionPathFailsClosed(t *testing.T) {
	t.Parallel()

	const base = "/api/dustpan/v1/namespaces/"

	same := rigOptions{
		withoutReplayRecords: false,
		serviceAuthorizer:    nil,
		preMergeApply:        false,
		collection:           nil,
		withoutCollections:   false,
		withoutConnections:   false,
	}
	none := same
	none.withoutCollections = true

	row := func(c *collection.Collection) rigOptions {
		o := same
		o.collection = c

		return o
	}

	for name, tc := range map[string]struct {
		path string
		opts rigOptions
	}{
		"unknown collection":       {base + "acme/collections/absent/settings/unit-defaults", same},
		"unknown namespace":        {base + "absent/collections/payments/settings/unit-defaults", same},
		"another namespace":        {base + "other/collections/payments/settings/unit-defaults", same},
		"name that leaves":         {base + "acme/collections/..%2Fpayments/settings/unit-defaults", same},
		"name with a line break":   {base + "acme/collections/payments%0A/settings/unit-defaults", same},
		"no collection service":    {collectionPath, none},
		"row of another namespace": {collectionPath, row(storedCollection("beta", "payments", "col-1"))},
		"row of another name":      {collectionPath, row(storedCollection("acme", "search", "col-1"))},
		"row with no stable ID":    {collectionPath, row(storedCollection("acme", "payments", ""))},
		"row with a bad stable ID": {collectionPath, row(storedCollection("acme", "payments", "col 1\n"))},
		"row with another live ID": {collectionPath, row(storedCollection("acme", "payments", "col-2"))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			holds := append(fullAccess(), "namespace:read other", "collection:read other/payments",
				"collection:set-unit-defaults other/payments")
			r := newRigFull(t, suggester{err: nil}, tc.opts, holds...)

			wantStatus(t, r.call(t, http.MethodGet, tc.path, "", nil), http.StatusNotFound,
				errcode.UnitSettingsNotFound)

			// The fake store has no collection check on a write, so the ID of the row alone
			// does not stop this one.
			if name == "row with another live ID" {
				return
			}

			wantStatus(t, r.call(t, http.MethodPut, tc.path, timingBody("post-merge", true), ifMatch(`"0"`)),
				http.StatusNotFound, errcode.UnitSettingsNotFound)

			if n := r.store.written(); n != 0 {
				t.Errorf("the store wrote %d times, want 0", n)
			}
		})
	}
}

// TestKeyedCollectionDefaultsRunOnce checks that a retry answers the stored answer.
func TestKeyedCollectionDefaultsRunOnce(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	header := keyedHeader("collection-1", `"0"`)

	first := r.call(t, http.MethodPut, collectionPath, timingBody("post-merge", true), header)
	wantStatus(t, first, http.StatusOK, "")

	second := r.call(t, http.MethodPut, collectionPath, timingBody("post-merge", true), header)
	if second.Body.String() != first.Body.String() || second.Header().Get(replayedHeader) != "true" ||
		second.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Errorf("the replay differs: %q and %q", first.Body, second.Body)
	}

	if n := r.store.written(); n != 1 {
		t.Errorf("the store wrote %d times, want 1", n)
	}
}

// TestKeyedCollectionDefaultsOfANewCollection checks that a key of a write on a deleted
// collection never answers for the new collection with the same name.
func TestKeyedCollectionDefaultsOfANewCollection(t *testing.T) {
	t.Parallel()

	row := storedCollection("acme", "payments", "col-1")
	r := newRigFull(t, suggester{err: nil}, rigOptions{
		withoutReplayRecords: false,
		serviceAuthorizer:    nil,
		preMergeApply:        false,
		collection:           row,
		withoutCollections:   false,
		withoutConnections:   false,
	}, fullAccess()...)
	header := keyedHeader("again-1", `"0"`)
	body := timingBody("post-merge", false)

	wantStatus(t, r.call(t, http.MethodPut, collectionPath, body, header), http.StatusOK, "")

	row.ID = "col-2"

	again := r.call(t, http.MethodPut, collectionPath, body, header)
	wantStatus(t, again, http.StatusUnprocessableEntity, errcode.RequestIdempotencyKeyReused)

	if again.Header().Get(replayedHeader) != "" || r.store.written() != 1 {
		t.Fatalf("answer = %s with %d writes, want no replay and one write", again.Body, r.store.written())
	}
}
