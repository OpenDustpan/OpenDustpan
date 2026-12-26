package changeorders_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/changeorders"
	"opendustpan.org/opendustpan/internal/api/idempotent"
)

func TestUploadKey(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"!", "a key~", strings.Repeat("x", 255)} {
		t.Run(fmt.Sprintf("length %d", len(key)), func(t *testing.T) {
			t.Parallel()
			s := newAccessSpy(t)
			s.keys = []string{key}
			target, ok, rec := s.run()
			if !ok || string(s.key) != key || target.Actor.PrincipalID != s.person.ID || target.Unit != s.unit ||
				s.trace != "TPDGNSURWAL" || len(s.entries) != 0 || len(rec.Header()) != 0 || rec.Body.Len() != 0 {
				t.Fatal("expected the verified target and exact key without a response or audit")
			}
			s.checkLog("")
		})
	}
}

func TestUploadKeyRefusal(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string][]string{
		"missing":   nil,
		"empty":     {""},
		"duplicate": {"private-key", "private-key"},
		"different": {"private-key", "other-key"},
		"long":      {strings.Repeat("x", 256)},
		"control":   {"private-key\tend"},
		"delete":    {"private-key\x7f"},
		"unicode":   {"private-keyé"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newAccessSpy(t)
			s.keys = keys
			rec := s.runKeyDenial("TPDGNSURWAL")
			code, message := idempotent.CodeInvalidKey, "Send one valid Idempotency-Key."
			if len(keys) == 0 {
				code, message = idempotent.CodeRequired, "Send Idempotency-Key."
			}
			want := fmt.Sprintf("{\"message\":%q,\"code\":400,\"errorCode\":%q}\n", message, code)
			if rec.Code != http.StatusBadRequest || rec.Body.String() != want || len(rec.Header()) != 2 ||
				rec.Header().
					Get("Content-Type") !=
					"application/json" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("expected only the fixed key refusal")
			}
			s.checkAudit(code)
			s.checkLog("")
		})
	}
}

func (s *accessSpy) runKeyDenial(trace string) *httptest.ResponseRecorder {
	s.t.Helper()
	target, ok, rec := s.run()
	var empty changeorders.UploadTarget
	if ok || s.key != "" || !reflect.DeepEqual(target, empty) || s.trace != trace {
		s.t.Fatalf("expected refusal after %s with no key or target, calls %q", trace, s.trace)
	}
	return rec
}

func TestUploadKeyAfterAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range uploadCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newAccessSpy(t)
			tc.change(s)
			s.keys = []string{"private-key", "other-key"}
			rec := s.runKeyDenial(tc.trace)
			s.checkAnswer(rec, tc.code)
			s.checkAudit(tc.code)
			s.checkLog(uploadStep(s.fail))
		})
	}
}

func TestUploadKeyAuditFailure(t *testing.T) {
	t.Parallel()
	s := newAccessSpy(t)
	s.keys, s.fail = nil, "audit"
	rec := s.runKeyDenial("TPDGNSURWAL")
	s.checkAnswer(rec, failed)
	s.checkAudit(idempotent.CodeRequired)
	s.checkLog("upload.audit")
}
