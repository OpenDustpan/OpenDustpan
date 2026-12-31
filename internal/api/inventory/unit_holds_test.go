package inventory_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
)

// holdReader records which IDs reached the second read.
type holdReader struct {
	*memReader

	calls [][]string
	rows  []changehold.UnitOpening
}

func (r *holdReader) OpenUnitHolds(_ context.Context, ns string, ids []string) ([]changehold.UnitOpening, error) {
	if ns != "acme" {
		return nil, changehold.ErrInvalid
	}
	r.calls = append(r.calls, slices.Clone(ids))

	return r.rows, nil
}

func newHoldReader() *holdReader {
	return &holdReader{
		memReader: &memReader{entries: unitEntries(), err: nil},
		calls:     nil,
		rows: []changehold.UnitOpening{{
			UnitID: acmeUnitID, Reference: "pulumi:acme/web/prod", OpenedAt: time.UnixMilli(1),
			Reason: changehold.OpenLeaseLost,
		}},
	}
}

// TestUnitHoldPage checks that only authorized units on this page reach
// the read, in one call. The caller has no permission to read jobs.
func TestUnitHoldPage(t *testing.T) {
	t.Parallel()

	r := newHoldReader()
	entries := r.entries["acme"]
	if len(entries) == 0 {
		t.Fatal("expected a seed unit in acme")
	}
	for _, name := range []string{"denied", "second", "third"} {
		e := entries[0]
		e.UnitID, e.Name = "stk-"+name, "web/"+name
		r.entries["acme"] = append(r.entries["acme"], e)
	}

	allow := grantAuthorizer{allow: map[string]bool{
		grant(identity.ActionNamespaceRead, "acme"):              true,
		grant(identity.ActionUnitRead, "pulumi:acme/web/prod"):   true,
		grant(identity.ActionUnitRead, "pulumi:acme/web/second"): true,
		grant(identity.ActionUnitRead, "pulumi:acme/web/third"):  true,
	}}
	h := newUnitHandlerLogged(t, allow, r, slog.New(slog.DiscardHandler))
	denied := getUnitByID(t, h, "stk-denied", "test-token")
	if denied.Code != http.StatusNotFound || len(r.calls) != 0 {
		t.Fatalf("denied GET = %d, holds read = %v", denied.Code, r.calls)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/dustpan/v1/namespaces/acme/units?pageSize=2", http.NoBody)
	req.Header.Set("Authorization", "token test-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var list struct {
		Units []map[string]any `json:"units"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Units) != 2 {
		t.Fatalf("list = %q, err %v", rec.Body.String(), err)
	}
	if len(r.calls) != 1 || !slices.Equal(r.calls[0], []string{acmeUnitID, "stk-second"}) {
		t.Fatalf("holds read = %v, want the two visible IDs in one call", r.calls)
	}

	got := decodeObject(t, getUnitByID(t, h, acmeUnitID, "test-token"))
	want := []any{map[string]any{"openedAt": "1970-01-01T00:00:00.001Z", "reason": "lease-lost-reported"}}
	if !reflect.DeepEqual(got["changeHolds"], want) || !reflect.DeepEqual(got, list.Units[0]) {
		t.Fatalf("unit = %v, list item = %v, want the same unit with %v", got, list.Units[0], want)
	}
	if _, found := list.Units[1]["changeHolds"]; found {
		t.Fatal("the second unit received another unit's hold")
	}
}

func TestUnitHoldHostileRows(t *testing.T) {
	t.Parallel()

	allow := grantAuthorizer{allow: map[string]bool{
		grant(identity.ActionNamespaceRead, "acme"):            true,
		grant(identity.ActionUnitRead, "pulumi:acme/web/prod"): true,
	}}

	for name, damage := range map[string]func(*changehold.UnitOpening){
		"wrong ID":       func(h *changehold.UnitOpening) { h.UnitID = "private" },
		"renamed":        func(h *changehold.UnitOpening) { h.Reference = "pulumi:acme/web/private" },
		"unknown reason": func(h *changehold.UnitOpening) { h.Reason = "private" },
		"missing time":   func(h *changehold.UnitOpening) { h.OpenedAt = time.Time{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newHoldReader()
			damage(&r.rows[0])
			h := newUnitHandlerLogged(t, allow, r, slog.New(slog.DiscardHandler))
			rec := getUnitByID(t, h, acmeUnitID, "test-token")
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "private") {
				t.Fatalf("GET = %d %q, want a generic server error", rec.Code, rec.Body.String())
			}
		})
	}
}

// unfilteredStateReader ignores the state filter of the store query, like a
// broken adapter that over-returns units. The HTTP filter must still check the
// open hold rows of a unit selected by state-not-stored.
type unfilteredStateReader struct {
	*holdReader
}

func (r *unfilteredStateReader) QueryUnits(
	_ context.Context, q coreinventory.UnitQuery,
) ([]coreinventory.Entry, error) {
	return r.entries[q.Namespace], nil
}

func TestUnitListStateNotStoredRechecksOpenHolds(t *testing.T) {
	t.Parallel()

	allow := grantAuthorizer{allow: map[string]bool{
		grant(identity.ActionNamespaceRead, "acme"):            true,
		grant(identity.ActionUnitRead, "pulumi:acme/web/prod"): true,
	}}
	base := newHoldReader()
	entries, ok := base.entries["acme"]
	if !ok || len(entries) == 0 {
		t.Fatal("expected a seed unit in acme")
	}
	base.entries["acme"] = []coreinventory.Entry{entries[0]}
	base.rows = nil
	reader := &unfilteredStateReader{holdReader: base}
	h := newUnitHandlerLogged(t, allow, reader, slog.New(slog.DiscardHandler))

	rec := authorizedGet(t, h, "/api/dustpan/v1/namespaces/acme/units?state=state-not-stored", "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET without holds = %d %s", rec.Code, rec.Body.String())
	}
	if got := decodeUnits(t, rec); len(got.Units) != 0 {
		t.Fatalf("GET without holds = %+v, want no unit", got.Units)
	}

	base.rows = []changehold.UnitOpening{{
		UnitID: acmeUnitID, Reference: "pulumi:acme/web/prod", OpenedAt: time.UnixMilli(1),
		Reason: changehold.OpenFinalStateMissing,
	}}
	rec = authorizedGet(t, h, "/api/dustpan/v1/namespaces/acme/units?state=state-not-stored", "test-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET with hold = %d %s", rec.Code, rec.Body.String())
	}
	got := decodeUnits(t, rec)
	if len(got.Units) != 1 || got.Units[0].UnitID != acmeUnitID {
		t.Fatalf("GET with hold = %+v, want the held unit", got.Units)
	}
}

func TestUnitHoldReportsStateNotStored(t *testing.T) {
	t.Parallel()

	allow := grantAuthorizer{allow: map[string]bool{
		grant(identity.ActionNamespaceRead, "acme"):            true,
		grant(identity.ActionUnitRead, "pulumi:acme/web/prod"): true,
	}}
	r := newHoldReader()
	r.rows[0].Reason = changehold.OpenFinalStateMissing
	h := newUnitHandlerLogged(t, allow, r, slog.New(slog.DiscardHandler))
	rec := getUnitByID(t, h, acmeUnitID, "test-token")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"state-not-stored"`) {
		t.Fatalf("GET = %d %q, want the state-not-stored state", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"reason":"final-state-missing"`) {
		t.Fatalf("GET = %q, want the final-state-missing hold", rec.Body.String())
	}
}
