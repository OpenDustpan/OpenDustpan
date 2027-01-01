package triggers_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// errStoreDown is a store failure that is no refusal.
var errStoreDown = errors.New("database down")

// TestSaveLimitRefusalIsAudited checks that a save that a trigger limit
// refuses answers 422 with the effective limit and writes one denied entry,
// on both save routes. Other store refusals write no denied entry.
func TestSaveLimitRefusalIsAudited(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		method string
		path   string
		err    error
		reason string
	}{
		{
			"create above the unit limit", http.MethodPost, basePath,
			&trigger.LimitError{Followers: false, Limit: 7}, "trigger limit of the unit is 7",
		},
		{
			"replace above the follower limit", http.MethodPut, basePath + "/trg-seed",
			fmt.Errorf("put trigger: %w", &trigger.LimitError{Followers: true, Limit: 3}),
			"follower limit of the source is 3",
		},
		{
			"other invalid save", http.MethodPost, basePath,
			fmt.Errorf("%w: a trigger keeps its unit and its kind", trigger.ErrInvalid), "",
		},
		{"store failure", http.MethodPost, basePath, errStoreDown, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
				guardOptions{records: store, limiter: writingLimiter()})
			seed(r)
			r.store.mu.Lock()
			r.store.putErr = tc.err
			r.store.mu.Unlock()

			code, body, _ := do(t, r, tc.method, tc.path, `{"kind":"schedule","frequency":{"preset":"daily"}}`)
			checkLimitDenial(t, store.denied(), limitAnswer{code: code, body: body}, tc.method, tc.reason)
		})
	}
}

// limitAnswer is the HTTP answer to a save.
type limitAnswer struct {
	code int
	body string
}

// checkLimitDenial checks one denied entry with reason for a limit refusal,
// and no entry when reason is empty.
func checkLimitDenial(t *testing.T, got []audit.Entry, answer limitAnswer, method, reason string) {
	t.Helper()

	if reason == "" {
		if len(got) != 0 {
			t.Fatalf("unexpected denied entry: %+v", got)
		}
		return
	}
	if answer.code != http.StatusUnprocessableEntity || !strings.Contains(answer.body, "trigger.invalid") {
		t.Fatalf("status = %d %s, want 422 trigger.invalid", answer.code, answer.body)
	}
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || got[0].ObjectID != netID ||
		!strings.HasPrefix(got[0].Reason, reason+" on "+method+" ") ||
		got[0].Namespace != "acme" || got[0].Action != string(trigger.SettingsAction) {
		t.Fatalf("want one denied save with reason %q, got %+v", reason, got)
	}
}

// TestSaveOfAGoneSourceIsADeniedRefusal checks a save that the store refuses
// because a delete removed the source after the manager found it. The answer
// is a 403 that names no unit and no driver text, and the refusal writes one
// denied entry.
func TestSaveOfAGoneSourceIsADeniedRefusal(t *testing.T) {
	t.Parallel()

	store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
		guardOptions{records: store, limiter: writingLimiter()})
	r.store.mu.Lock()
	r.store.putErr = fmt.Errorf("put trigger: the source: %w", trigger.ErrUnitGone)
	r.store.mu.Unlock()

	code, body, _ := do(t, r, http.MethodPost, basePath, `{"kind":"follows","source":{"id":"`+appID+`"}}`)
	if code != http.StatusForbidden || strings.Contains(body, appID) || strings.Contains(body, "unit not found") {
		t.Fatalf("status = %d %s, want 403 that names no unit", code, body)
	}

	got := store.denied()
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || got[0].Namespace != "acme" ||
		got[0].Action != string(trigger.SettingsAction) {
		t.Fatalf("want one denied save, got %+v", got)
	}
}

// TestSaveOfARefusedAuthorIsADeniedRefusal checks a save that the store refuses
// because a rule classified the author after the checks of the manager, or because
// it cannot read the classification. A classified author gets a 403 with the code of
// a saver, and a failed read gets the answer of a fault. Each refusal writes one
// denied entry on both save routes.
func TestSaveOfARefusedAuthorIsADeniedRefusal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err                error
		name, method, path string
		code, reason       string
		status             int
	}{
		{
			name: "create classified", method: http.MethodPost, path: basePath, err: trigger.ErrSaverClassified,
			status: http.StatusForbidden, code: errcode.TriggerSaverDenied, reason: errcode.TriggerSaverDenied,
		},
		{
			name: "replace classified", method: http.MethodPut, path: basePath + "/trg-seed",
			err: trigger.ErrSaverClassified, status: http.StatusForbidden, code: errcode.TriggerSaverDenied,
			reason: errcode.TriggerSaverDenied,
		},
		{
			name: "create unread", method: http.MethodPost, path: basePath,
			err:    fmt.Errorf("%w: %w", trigger.ErrSaverUnread, errStoreDown),
			status: http.StatusInternalServerError, code: errcode.ServerInternal,
			reason: "the classification of the author cannot be read",
		},
		{
			name: "replace unread", method: http.MethodPut, path: basePath + "/trg-seed",
			err:    fmt.Errorf("%w: %w", trigger.ErrSaverUnread, errStoreDown),
			status: http.StatusInternalServerError, code: errcode.ServerInternal,
			reason: "the classification of the author cannot be read",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
				guardOptions{records: store, limiter: writingLimiter()})
			seed(r)
			r.store.mu.Lock()
			r.store.putErr = fmt.Errorf("put trigger: %w", tc.err)
			r.store.mu.Unlock()

			code, body, _ := do(t, r, tc.method, tc.path, `{"kind":"schedule","frequency":{"preset":"daily"}}`)
			if code != tc.status || !strings.Contains(body, tc.code) || strings.Contains(body, errStoreDown.Error()) {
				t.Fatalf("status = %d %s, want %d %s and no text of the store", code, body, tc.status, tc.code)
			}

			got := store.denied()
			if len(got) != 1 || got[0].Action != string(trigger.SettingsAction) || got[0].ObjectID != netID ||
				!strings.HasPrefix(got[0].Reason, tc.reason) {
				t.Fatalf("want one denied save with the reason, got %+v", got)
			}
		})
	}
}
