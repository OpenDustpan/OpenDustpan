package triggers_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func TestScheduleTriggerRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method string
		stage  string
	}{
		{http.MethodPost, "preflight"},
		{http.MethodPut, "preflight"},
		{http.MethodPost, "write"},
		{http.MethodPut, "write"},
	} {
		t.Run(tc.method+"/"+tc.stage, func(t *testing.T) {
			method := tc.method
			t.Parallel()
			records := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
				guardOptions{records: records, limiter: writingLimiter()})
			if tc.stage == "write" {
				r.store.putErr = runner.ErrPoolRequired
			} else {
				r.pools.Rows = nil
			}
			path := basePath
			pattern := method + " /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers"
			if method == http.MethodPut {
				seed(r)
				old := r.store.triggers["trg-seed"]
				old.Enabled = false
				r.store.plant(old)
				path += "/trg-seed"
				pattern += "/{trigger_id}"
			}
			before := maps.Clone(r.store.triggers)
			status, body, header := do(t, r, method, path, scheduleDoc)
			if status != http.StatusConflict || header.Get("Location") != "" || r.store.written() != 0 ||
				!maps.Equal(before, r.store.triggers) ||
				r.disp.fires() != 0 {
				t.Fatalf("save status %d, writes %d, want 409 without a change", status, r.store.written())
			}
			checkScheduleAnswer(t, body)
			checkScheduleAudit(t, records.denied(), pattern)
		})
	}
}

func checkScheduleAnswer(t *testing.T, body string) {
	t.Helper()
	got := decode[struct {
		Code string            `json:"errorCode"`
		Args map[string]string `json:"errorArgs"`
	}](t, body)
	if got.Code != "runner.pool-required" ||
		!maps.Equal(got.Args, map[string]string{"purpose": "jobs", "feature": "schedule-triggers"}) ||
		strings.Contains(body, "trg-") {
		t.Fatal("wrong schedule refusal")
	}
}

func checkScheduleAudit(t *testing.T, entries []audit.Entry, pattern string) {
	t.Helper()
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want one", len(entries))
	}
	e := entries[0]
	if e.Namespace != "acme" || e.ObjectID != netID || e.Subject != ada || e.Outcome != audit.OutcomeDenied ||
		e.Action != string(trigger.SettingsAction) ||
		e.Reason != "runner.pool-required on "+pattern ||
		e.JobID != "" {
		t.Fatal("wrong save denial")
	}
}

func TestSchedulePoolReadOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		grants []string
		body   string
		status int
	}{
		{"cannot read", nil, scheduleDoc, http.StatusNotFound},
		{"cannot manage", []string{"namespace:read acme", "unit:read opentofu:acme/net", "unit:run-plan opentofu:acme/net"}, scheduleDoc, http.StatusForbidden},
		{"cannot start", []string{"namespace:read acme", "unit:read opentofu:acme/net", "unit:manage opentofu:acme/net"}, scheduleDoc, http.StatusForbidden},
		{"invalid", holdsAll(), `{"kind":"schedule","frequency":{"preset":"bad"}}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, newAuthorizer(tc.grants...))
			r.pools.Rows = nil
			status, body, _ := do(t, r, http.MethodPost, basePath, tc.body)
			if status != tc.status || len(r.pools.Reads) != 0 || r.store.written() != 0 ||
				strings.Contains(body, "runner.pool-required") {
				t.Fatalf("got %d, reads %d, writes %d", status, len(r.pools.Reads), r.store.written())
			}
		})
	}
}

func TestSchedulePoolReadFailure(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	r := newRigLogged(t, newAuthorizer(holdsAll()...), slog.New(slog.NewTextHandler(&logs, nil)))
	r.pools.Rows[0].ID = "rp-private-canary"
	r.pools.Rows[0].Name = "name-private-canary"
	r.pools.Err = fmt.Errorf("read-private-canary: %w", runner.ErrPoolRequired)
	status, body, header := do(t, r, http.MethodPost, basePath, scheduleDoc)
	if status != http.StatusInternalServerError || len(r.pools.Reads) != 1 || r.store.written() != 0 ||
		header.Get("Location") != "" ||
		strings.Contains(body+logs.String()+fmt.Sprint(header), "private-canary") ||
		strings.Contains(body, "runner.pool-required") {
		t.Fatal("partial pool result disclosed or used")
	}
}

func TestScheduleSaverDenialMasksPool(t *testing.T) {
	t.Parallel()
	for _, err := range []error{errors.Join(trigger.ErrSaverDenied, runner.ErrPoolRequired), errors.Join(runner.ErrPoolRequired, trigger.ErrSaverDenied)} {
		r := fullRig(t)
		r.savers.err = err
		status, body, _ := do(t, r, http.MethodPost, basePath, scheduleDoc)
		if status != http.StatusForbidden || len(r.pools.Reads) != 0 || r.store.written() != 0 ||
			strings.Contains(body, "pool-required") {
			t.Fatal("pool refusal masked the saver denial")
		}
	}
}
