package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
)

// preconditions are the values of If-None-Match and of If-Match.
type preconditions struct{ noneMatch, match []string }

// onlyCreate is the header If-None-Match: *.
func onlyCreate() preconditions { return preconditions{noneMatch: []string{"*"}, match: nil} }

// putPrecondition sends a PUT of doc to target with the headers of pre.
func putPrecondition(
	t *testing.T, h http.Handler, target, doc string, pre preconditions,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, target, strings.NewReader(doc))
	req.RemoteAddr = ipTestRemote
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header["If-None-Match"] = pre.noneMatch
	req.Header["If-Match"] = pre.match

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// createOnlyItem is one object that a create-only put can make.
type createOnlyItem struct{ name, target, doc string }

// createOnlyItems returns one object of each kind at each scope level that
// holds the kind.
func createOnlyItems() []createOnlyItem {
	var out []createOnlyItem

	for _, sc := range gateScenarioScopes() {
		for _, res := range gateScenarioResources() {
			if res.single && !sc.hasDefault {
				continue
			}

			target := sc.base + "/" + res.segment
			if !res.single {
				target += "/once"
			}

			out = append(out, createOnlyItem{name: sc.infix + res.singular, target: target, doc: res.doc})
		}
	}

	return out
}

// TestCreateOnlyPutNeverReplaces proves for each kind and scope level that
// If-None-Match: * makes an object that does not exist, and answers 412 and
// changes nothing for one that exists.
func TestCreateOnlyPutNeverReplaces(t *testing.T) {
	t.Parallel()

	for _, item := range createOnlyItems() {
		t.Run(item.name, func(t *testing.T) {
			t.Parallel()

			_, h := newGateHandler(t, adminGatesAndInstallation())

			first := putPrecondition(t, h, item.target, item.doc, onlyCreate())
			wantStatus(t, first, http.StatusOK)

			if got := first.Header().Get("ETag"); got != `"1"` {
				t.Errorf("ETag of the new object = %s, want version 1", got)
			}

			again := putPrecondition(t, h, item.target, item.doc, onlyCreate())
			wantStatus(t, again, http.StatusPreconditionFailed)
			wantCode(t, again, errcode.GateObjectExists)

			read := serveGate(t, h, gateCall{http.MethodGet, item.target, "", ""})
			wantStatus(t, read, http.StatusOK)

			if got := read.Header().Get("ETag"); got != `"1"` {
				t.Errorf("ETag after the refused put = %s, want version 1", got)
			}
		})
	}
}

// TestCreateOnlyPutRefusesAnUnclearPrecondition sends the header forms that
// the server does not take. Each one answers 400 and stores nothing: a
// precondition that is ignored would replace the object.
func TestCreateOnlyPutRefusesAnUnclearPrecondition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		noneMatch, match []string
	}{
		{"a version", []string{`"1"`}, nil},
		{"a quoted star", []string{`"*"`}, nil},
		{"a list with a star", []string{`*, "1"`}, nil},
		{"two headers", []string{"*", "*"}, nil},
		{"a star after a version", []string{`"1"`, "*"}, nil},
		{"empty", []string{""}, nil},
		{"with If-Match", []string{"*"}, []string{`"1"`}},
		{"with an empty If-Match", []string{"*"}, []string{""}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, h := newGateHandler(t, adminGates())
			target := gateBase + "acme/gates/once"

			rec := putPrecondition(t, h, target, freezeGateDoc, preconditions{noneMatch: tt.noneMatch, match: tt.match})
			wantStatus(t, rec, http.StatusBadRequest)
			wantCode(t, rec, errcode.RequestIfNoneMatchInvalid)

			wantStatus(t, serveGate(t, h, gateCall{http.MethodGet, target, "", ""}), http.StatusNotFound)
		})
	}
}

// TestCreateOnlyRefusalLeavesARecord proves for each kind that a refused
// create-only put writes one denied audit entry with the code of the refusal.
func TestCreateOnlyRefusalLeavesARecord(t *testing.T) {
	t.Parallel()

	both := preconditions{noneMatch: []string{"*"}, match: []string{`"1"`}}

	for _, res := range gateScenarioResources() {
		for _, tt := range []struct {
			pre  preconditions
			code string
		}{{onlyCreate(), errcode.GateObjectExists}, {both, errcode.RequestIfNoneMatchInvalid}} {
			t.Run(res.singular+"/"+tt.code, func(t *testing.T) {
				t.Parallel()

				st, h := newGateHandler(t, adminGates())

				target := gateBase + "acme/" + res.segment
				if !res.single {
					target += "/once"
				}

				wantStatus(t, putPrecondition(t, h, target, res.doc, onlyCreate()), http.StatusOK)
				wantCode(t, putPrecondition(t, h, target, res.doc, tt.pre), tt.code)

				reason := tt.code
				if res.segment == "ownership-rules" {
					// The entry of an ownership rule names the rule too.
					reason += ": ownership rule namespace/acme/once"
				}

				checkDeniedGateEntry(t, listNamespaceEntries(t, st, "acme"), reason)
			})
		}
	}
}

// lateGates hides each stored object from the reads of the handler, as if
// another request made the object after the read.
type lateGates struct{ apiserver.GateConfig }

func (lateGates) Gate(context.Context, gate.Scope, gate.ID) (gate.Gate, error) {
	return gate.Gate{}, gate.ErrNotFound
}

func (lateGates) AccessLimit(context.Context, gate.Scope, gate.ID) (gate.AccessLimit, error) {
	return gate.AccessLimit{}, gate.ErrNotFound
}

func (lateGates) ApprovalRule(context.Context, gate.Scope, gate.ID) (gate.ApprovalRule, error) {
	return gate.ApprovalRule{}, gate.ErrNotFound
}

func (lateGates) ApprovalDefault(context.Context, gate.Scope) (gate.ApprovalDefault, error) {
	return gate.ApprovalDefault{}, gate.ErrNotFound
}

// TestCreateOnlyPutIsCheckedInTheWrite proves that the transaction of the
// write refuses an object that the read of the handler did not see. The same
// race without the header keeps the code of a version conflict.
func TestCreateOnlyPutIsCheckedInTheWrite(t *testing.T) {
	t.Parallel()

	for _, res := range gateScenarioResources() {
		t.Run(res.singular, func(t *testing.T) {
			t.Parallel()

			h := newGateEnvWrapped(t, adminGates(), false, func(inner apiserver.GateConfig) apiserver.GateConfig {
				return lateGates{GateConfig: inner}
			})

			target := gateBase + "acme/" + res.segment
			if !res.single {
				target += "/once"
			}

			wantStatus(t, putPrecondition(t, h, target, res.doc, onlyCreate()), http.StatusOK)

			late := putPrecondition(t, h, target, res.doc, onlyCreate())
			wantStatus(t, late, http.StatusPreconditionFailed)
			wantCode(t, late, errcode.GateObjectExists)

			plain := putPrecondition(t, h, target, res.doc, preconditions{noneMatch: nil, match: nil})

			if res.segment == "path-sets" || res.segment == "ownership-rules" {
				// A replace of these objects needs the version.
				wantStatus(t, plain, http.StatusPreconditionRequired)
				wantCode(t, plain, errcode.RequestPreconditionRequired)
			} else {
				wantStatus(t, plain, http.StatusConflict)
				wantCode(t, plain, errcode.GateVersionConflict)
			}

			if got := successfulWrites(t, h, strings.TrimPrefix(target, gateBase+"acme/")); got != 1 {
				t.Errorf("the audit log holds %d writes of the object, want 1", got)
			}
		})
	}
}

// successfulWrites returns the count of the audit entries of acme for a write
// that the server made of the object with the suffix.
func successfulWrites(t *testing.T, h gateEnv, suffix string) int {
	t.Helper()

	writes := 0

	entries := listNamespaceEntries(t, h.env.store, "acme")
	for i := range entries {
		if e := &entries[i]; e.Outcome == audit.OutcomeSuccess && strings.HasSuffix(e.Object, suffix) {
			writes++
		}
	}

	return writes
}
