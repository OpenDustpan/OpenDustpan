package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// sessionKeyDoc is one version of the ring on the wire.
type sessionKeyDoc struct {
	KeyID     string `json:"id"`
	State     string `json:"state"`
	CreatedAt string `json:"createdAt"`
	SealsFrom string `json:"sealsFrom"`
}

// sessionKeyRotationDoc is the rotation values of the ring on the wire.
type sessionKeyRotationDoc struct {
	PeriodLayer         string `json:"periodLayer"`
	PeriodDays          int    `json:"periodDays"`
	SealCountLimit      int64  `json:"sealCountLimit"`
	SealDelaySeconds    int64  `json:"sealDelaySeconds"`
	RetireAfterSeconds  int64  `json:"retireAfterSeconds"`
	SealToRetireSeconds int64  `json:"sealToRetireSeconds"`
	StaleAfterSeconds   int64  `json:"staleAfterSeconds"`
}

// sessionKeysDoc is the ring on the wire.
type sessionKeysDoc struct {
	Keys     []sessionKeyDoc       `json:"keys"`
	Purposes []string              `json:"purposes"`
	Rotation sessionKeyRotationDoc `json:"rotation"`
}

// sessionKeysEnv is a handler with a ring and a settings service over one
// SQLite store.
type sessionKeysEnv struct {
	h       testHandler
	st      *sqlite.Store
	wrapper *secret.BuiltinWrapper
}

// countingAuthorizer allows the first allow calls of the action, then denies
// it, so that a case reaches the check of a handler after the route table
// allowed the request.
type countingAuthorizer struct {
	selectiveAuthorizer

	calls  *atomic.Int64
	action identity.Action
	allow  int64
}

func (a countingAuthorizer) Authorize(_ context.Context, p identity.Principal, action identity.Action,
	obj identity.Object,
) error {
	if action == a.action && a.calls.Add(1) > a.allow {
		return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
	}

	return nil
}

// newSessionKeysEnv returns a handler with a ring whose route authorization
// runs with authz, and whose fresh-step policy answers fresh.
func newSessionKeysEnv(t *testing.T, authz identity.Authorizer, fresh bool) sessionKeysEnv {
	t.Helper()

	st := openRouteTestStore(t)

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	reg, err := setting.NewRegistry(session.KeyRotationSettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	settings := setting.NewService(st.SettingStore(), reg, nil, st, nil)

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}

	wrapper, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	ring, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: st, Wrapper: wrapper, Clock: time.Now,
		Setting: func(ctx context.Context) (sessionkeysvc.RotationSetting, error) {
			item, readErr := settings.Effective(ctx, setting.InstallationScope(), session.SettingKeyRotationDays)
			if readErr != nil {
				return sessionkeysvc.RotationSetting{}, readErr
			}

			days, parseErr := session.ParseKeyRotationDays(item.Value)

			return sessionkeysvc.RotationSetting{Layer: string(item.Source), Days: days}, parseErr
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err != nil {
		t.Fatalf("NewRing: %v", err)
	}

	cfg := settingsConfig(t, st, namespaces, authz, settings)
	cfg.SessionKeys = ring

	h, err := newCheckedHandler(t, cfg)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	h.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return fresh }))

	return sessionKeysEnv{h: h, st: st, wrapper: wrapper}
}

// send sends one request with the test token.
func (e sessionKeysEnv) send(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	return rec
}

// read reads the ring and fails t on another status than 200.
func (e sessionKeysEnv) read(t *testing.T) sessionKeysDoc {
	t.Helper()

	return decodeRing(t, e.send(t, http.MethodGet, "/api/dustpan/v1/session-keys", ""))
}

// decodeRing reads a 200 answer as the ring.
func decodeRing(t *testing.T, rec *httptest.ResponseRecorder) sessionKeysDoc {
	t.Helper()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var doc sessionKeysDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	return doc
}

// wantKeyCode fails t unless rec has status and the error code code.
func wantKeyCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if rec.Code != status || !strings.Contains(rec.Body.String(), `"`+code+`"`) {
		t.Fatalf("answer = %d %s, want %d with %s", rec.Code, rec.Body.String(), status, code)
	}
}

// failures returns the entries of @server with an outcome other than
// success.
func failures(t *testing.T, st *sqlite.Store) []audit.Entry {
	t.Helper()

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Outcome != audit.OutcomeSuccess {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// allowEach is an authorizer that allows each action.
func allowEach() selectiveAuthorizer {
	return selectiveAuthorizer{deny: map[identity.Action]bool{}}
}

const rotatePath = "/api/dustpan/v1/session-keys/rotate"

func TestSessionKeysRoute(t *testing.T) {
	t.Parallel()

	t.Run("TheReadShowsTheEffectiveValuesAndNoKey", sessionKeysRead)
	t.Run("TheReadNeedsManageSignIn", sessionKeysReadDenied)
	t.Run("TheHandlerChecksTheActionAlone", sessionKeysHandlerDenied)
	t.Run("ARotationNeedsAReason", sessionKeysReason)
	t.Run("AnUnknownFieldIsRefused", sessionKeysUnknownField)
	t.Run("RetireAllWithTheSettingOff", sessionKeysRetireAllOff)
	t.Run("RetireAllWithTheSettingOn", sessionKeysRetireAllOn)
	t.Run("ARotationWithoutRetireAllNeedsNoStep", sessionKeysRotateNoStep)
	t.Run("TheSettingsShowThePeriod", sessionKeysSetting)
}

func sessionKeysRead(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), false)
	rec := e.send(t, http.MethodGet, "/api/dustpan/v1/session-keys", "")
	doc := decodeRing(t, rec)

	if len(doc.Keys) != 1 || doc.Keys[0].State != "sealing" || !strings.HasPrefix(doc.Keys[0].KeyID, "sk-") {
		t.Fatalf("keys = %+v, want one sealing version", doc.Keys)
	}

	want := sessionKeyRotationDoc{
		PeriodLayer: "default", PeriodDays: 30, SealCountLimit: session.KeySealCountRotate, SealDelaySeconds: 300,
		RetireAfterSeconds: 604860, SealToRetireSeconds: 604800, StaleAfterSeconds: 300,
	}
	if doc.Rotation != want {
		t.Fatalf("rotation = %+v, want %+v", doc.Rotation, want)
	}

	if len(doc.Purposes) != 2 || doc.Purposes[0] != "opendustpan plugin-download-url v1" ||
		doc.Purposes[1] != "opendustpan registry-file-url v1" {
		t.Fatalf("purposes = %v", doc.Purposes)
	}

	stored, err := e.st.ListKeys(t.Context())
	if err != nil {
		t.Fatalf("ListKeys: %v", err)
	}

	body := rec.Body.String()
	for _, part := range []string{stored[0].WrapperID, string(stored[0].Ciphertext), e.wrapper.ID(), "wrapper", "cipher"} {
		if strings.Contains(body, part) {
			t.Fatalf("the read holds %q: %s", part, body)
		}
	}

	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the read is not no-store")
	}
}

func sessionKeysReadDenied(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, selectiveAuthorizer{deny: map[identity.Action]bool{
		identity.ActionServerManageSignIn: true,
	}}, false)

	wantKeyCode(t, e.send(t, http.MethodGet, "/api/dustpan/v1/session-keys", ""), http.StatusForbidden, "access.denied")
	wantKeyCode(t, e.send(t, http.MethodPost, rotatePath, `{"reason":"r"}`), http.StatusForbidden, "access.denied")

	got := failures(t, e.st)
	if len(got) == 0 || got[0].Action != string(identity.ActionServerManageSignIn) {
		t.Fatalf("denial entries = %+v, want one of %s", got, identity.ActionServerManageSignIn)
	}
}

func sessionKeysHandlerDenied(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/api/dustpan/v1/session-keys", rotatePath} {
		var calls atomic.Int64

		e := newSessionKeysEnv(
			t,
			countingAuthorizer{
				deny:   nil,
				calls:  &calls,
				action: identity.ActionServerManageSignIn,
				allow:  1,
			},
			false,
		)
		calls.Store(-100)
		before := len(e.read(t).Keys)

		calls.Store(0)

		method := http.MethodGet
		if path == rotatePath {
			method = http.MethodPost
		}

		wantKeyCode(
			t,
			e.send(t, method, path, `{"reason":"rotate","retireAll":true}`),
			http.StatusForbidden,
			"access.denied",
		)

		if len(failures(t, e.st)) == 0 {
			t.Fatalf("%s: the handler denial wrote no entry", path)
		}

		calls.Store(-100)

		if after := len(e.read(t).Keys); after != before {
			t.Fatalf("%s: the ring changed after a denial", path)
		}
	}
}

func sessionKeysReason(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), false)

	for _, body := range []string{
		`{"reason":""}`, `{}`, `{"reason":"   "}`, `{"reason":"` + strings.Repeat("r", 501) + `"}`,
		`{"reason":"a\u200bb"}`,
	} {
		wantKeyCode(t, e.send(t, http.MethodPost, rotatePath, body), http.StatusBadRequest, "session.reason-required")
	}

	if got := len(e.read(t).Keys); got != 1 {
		t.Fatalf("keys = %d after refused rotations, want 1", got)
	}

	if len(failures(t, e.st)) != 5 {
		t.Fatalf("failure entries = %d, want 5", len(failures(t, e.st)))
	}

	doc := decodeRing(t, e.send(t, http.MethodPost, rotatePath, `{"reason":"`+strings.Repeat("r", 500)+`"}`))
	if len(doc.Keys) != 2 || doc.Keys[0].State != "opening" {
		t.Fatalf("keys = %+v, want a new version that waits to seal", doc.Keys)
	}
}

func sessionKeysUnknownField(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), false)

	for _, body := range []string{
		`{"reason":"r","retireAll":false,"keyId":"sk-aaaaaaaaaaaaaaaaaaaa"}`, `{"reason":"r","reason":"s"}`,
		`{"reason":"r","retireAll":"yes"}`, `[]`, `not json`,
	} {
		wantKeyCode(t, e.send(t, http.MethodPost, rotatePath, body), http.StatusBadRequest, "request.body-invalid")
	}

	if got := len(e.read(t).Keys); got != 1 {
		t.Fatalf("keys = %d after refused bodies, want 1", got)
	}
}

func sessionKeysRetireAllOff(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), false)
	first := e.read(t).Keys[0].KeyID

	doc := decodeRing(t, e.send(t, http.MethodPost, rotatePath, `{"reason":"compromise","retireAll":true}`))
	if len(doc.Keys) != 1 || doc.Keys[0].KeyID == first || doc.Keys[0].State != "sealing" {
		t.Fatalf("keys = %+v, want only a new version that seals", doc.Keys)
	}
}

func sessionKeysRetireAllOn(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), true)
	first := e.read(t).Keys[0].KeyID

	wantKeyCode(t, e.send(t, http.MethodPost, rotatePath, `{"reason":"compromise","retireAll":true}`),
		http.StatusForbidden, "mfa.fresh-step-required")

	// The handler checks the reason before the fresh step and before the
	// ring, so only its own check gives this code.
	wantKeyCode(t, e.send(t, http.MethodPost, rotatePath, `{"reason":" ","retireAll":true}`),
		http.StatusBadRequest, "session.reason-required")

	doc := e.read(t)
	if len(doc.Keys) != 1 || doc.Keys[0].KeyID != first {
		t.Fatalf("keys = %+v, want the ring unchanged", doc.Keys)
	}

	if len(failures(t, e.st)) != 2 {
		t.Fatalf("failure entries = %+v, want 2", failures(t, e.st))
	}
}

func sessionKeysRotateNoStep(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), true)

	doc := decodeRing(t, e.send(t, http.MethodPost, rotatePath, `{"reason":"routine"}`))
	if len(doc.Keys) != 2 {
		t.Fatalf("keys = %+v, want 2", doc.Keys)
	}
}

func sessionKeysSetting(t *testing.T) {
	t.Parallel()

	e := newSessionKeysEnv(t, allowEach(), false)

	rec := e.send(t, http.MethodGet, "/api/dustpan/v1/settings", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), session.SettingKeyRotationDays) {
		t.Fatalf("settings = %d %s, want %s", rec.Code, rec.Body.String(), session.SettingKeyRotationDays)
	}
}
