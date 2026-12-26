package triggers_test

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// errPoolsDown is a failed read of the runner pools.
var errPoolsDown = errors.New("pool store is down")

// poolCase is one save of TestTriggerRefusedWithoutRunnerPool. want 0 asks
// for the denial of a caller without the actions.
type poolCase struct {
	name     string
	method   string
	path     string
	holds    []string
	poolsErr error
	want     int
	wantCode string
	denied   int
}

// TestTriggerRefusedWithoutRunnerPool checks the save of a trigger in a
// namespace with no runner pool for jobs. Each save route answers 409
// runner.pool-required with its arguments, writes one denied entry with the
// code, and writes no trigger. A caller without the actions gets the denial,
// never 409. A failed read of the pools refuses the save.
func TestTriggerRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()

	const saveBody = `{"kind":"review-request-push"}`

	for _, tc := range []poolCase{
		{"create", http.MethodPost, basePath, holdsAll(), nil, http.StatusConflict, "runner.pool-required", 1},
		{
			"replace", http.MethodPut, basePath + "/trg-seed", holdsAll(), nil,
			http.StatusConflict, "runner.pool-required", 1,
		},
		{"caller without the actions", http.MethodPost, basePath, []string{"namespace:read acme"}, nil, 0, "", 1},
		{
			"failed read of the pools", http.MethodPost, basePath, holdsAll(), errPoolsDown,
			http.StatusInternalServerError, "", 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			r := newRigGuarded(t, newAuthorizer(tc.holds...), slog.New(slog.DiscardHandler), nil,
				guardOptions{records: store, limiter: writingLimiter()})
			r.store.plant(trigger.Trigger{
				ID: "trg-seed", Unit: unitNet(), Kind: trigger.KindReviewRequestPush,
				Frequency: trigger.Frequency{Preset: "", Cron: ""}, Source: noUnit(), Enabled: true,
				LastSaver: ada, RunAsID: "", Paths: trigger.StoredPaths(""), LastSaverID: "prn-" + ada,
			})
			r.pools.Rows, r.pools.Err = nil, tc.poolsErr
			writes := r.storeWrites()

			code, body, _ := do(t, r, tc.method, tc.path, saveBody)
			if r.storeWrites() != writes {
				t.Fatalf("the refused save wrote %d triggers", r.storeWrites()-writes)
			}

			checkPoolRefusal(t, &tc, limitAnswer{code: code, body: body}, store.denied())
		})
	}
}

// checkPoolRefusal checks the answer and the denied entries of one save of
// tc.
func checkPoolRefusal(t *testing.T, tc *poolCase, answer limitAnswer, got []audit.Entry) {
	t.Helper()

	if tc.want == 0 {
		// A denial is 403 or 404, never the pool refusal.
		if (answer.code != http.StatusForbidden && answer.code != http.StatusNotFound) ||
			strings.Contains(answer.body, "pool") {
			t.Fatalf("status = %d %s, want the denial and no word of the pool", answer.code, answer.body)
		}
		if len(got) != tc.denied {
			t.Fatalf("denied entries = %+v, want %d", got, tc.denied)
		}
		for i := range got {
			if strings.HasPrefix(got[i].Reason, "runner.pool-required") {
				t.Fatalf("entry %d = %+v, want the denial without the code of the pool refusal", i, got[i])
			}
		}
		return
	}

	if answer.code != tc.want {
		t.Fatalf("status = %d %s, want %d", answer.code, answer.body, tc.want)
	}
	if tc.wantCode != "" {
		checkPoolAnswer(t, answer.body, tc.wantCode)
	}

	checkPoolEntries(t, tc, got)
}

// checkPoolEntries checks that got holds tc.denied denied saves with the code
// of the pool refusal.
func checkPoolEntries(t *testing.T, tc *poolCase, got []audit.Entry) {
	t.Helper()

	if len(got) != tc.denied {
		t.Fatalf("denied entries = %+v, want %d", got, tc.denied)
	}
	for i := range got {
		if got[i].Outcome != audit.OutcomeDenied || got[i].Namespace != "acme" ||
			got[i].Action != string(trigger.SettingsAction) ||
			!strings.HasPrefix(got[i].Reason, "runner.pool-required on "+tc.method+" ") {
			t.Fatalf("entry %d = %+v, want a denied save with the code of the pool refusal", i, got[i])
		}
	}
}

// checkPoolAnswer checks the code and the arguments of a pool refusal.
func checkPoolAnswer(t *testing.T, body, code string) {
	t.Helper()

	got := decode[struct {
		Code string            `json:"errorCode"`
		Args map[string]string `json:"errorArgs"`
	}](t, body)
	if got.Code != code || got.Args["purpose"] != "jobs" || got.Args["feature"] != "run-triggers" {
		t.Fatalf("answer = %s, want %s with purpose jobs and feature run-triggers", body, code)
	}
}

// TestTriggerDenialWithPoolCauseWritesOneEntry checks the audit of a save
// refusal that is a denial and also wraps runner.ErrPoolRequired. The handler
// writes the one entry of the denial and never a second entry with the code of
// the pool refusal, and the answer does not name the pool.
func TestTriggerDenialWithPoolCauseWritesOneEntry(t *testing.T) {
	t.Parallel()

	store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
		guardOptions{records: store, limiter: writingLimiter()})
	r.savers.err = &trigger.DeniedError{
		Action: trigger.SettingsAction, Object: identity.NamespaceObject("acme"), Cause: runner.ErrPoolRequired,
	}
	writes := r.storeWrites()

	code, body, _ := do(t, r, http.MethodPost, basePath, `{"kind":"review-request-push"}`)
	if r.storeWrites() != writes {
		t.Fatalf("the refused save wrote %d triggers", r.storeWrites()-writes)
	}
	if (code != http.StatusForbidden && code != http.StatusNotFound) || strings.Contains(body, "pool") {
		t.Fatalf("status = %d %s, want the denial and no word of the pool", code, body)
	}

	got := store.denied()
	if len(got) != 1 || strings.HasPrefix(got[0].Reason, "runner.pool-required") {
		t.Fatalf("denied entries = %+v, want the one entry of the denial", got)
	}
}
