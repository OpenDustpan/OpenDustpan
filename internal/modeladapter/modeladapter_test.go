package modeladapter_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
	"opendustpan.org/opendustpan/pkg/egress"
)

func now() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

func TestErrorMapping_Table(t *testing.T) {
	t.Parallel()

	s := settings(t, []string{"plan_used_up"}, []string{"too_long", "413_code"})

	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"401", 401, `{}`, agent.ErrModelAuth},
		{"403", 403, `{}`, agent.ErrModelAuth},
		{"402", 402, `{}`, agent.ErrModelQuota},
		{"429 quota code", 429, `{"error":{"code":"plan_used_up"}}`, agent.ErrModelQuota},
		{"429 quota type", 429, `{"error":{"type":"plan_used_up"}}`, agent.ErrModelQuota},
		{"429 numeric code is not quota", 429, `{"error":{"code":429}}`, agent.ErrModelRateLimited},
		{"429 other", 429, `{"error":{"code":"slow_down"}}`, agent.ErrModelRateLimited},
		{"429 no body", 429, ``, agent.ErrModelRateLimited},
		{"408", 408, ``, agent.ErrModelUnavailable},
		{"409", 409, ``, agent.ErrModelUnavailable},
		{"500", 500, ``, agent.ErrModelUnavailable},
		{"502", 502, ``, agent.ErrModelUnavailable},
		{"503", 503, ``, agent.ErrModelUnavailable},
		{"504", 504, ``, agent.ErrModelUnavailable},
		{"529", 529, ``, agent.ErrModelUnavailable},
		{"400 context code", 400, `{"error":{"code":"too_long"}}`, agent.ErrContextTooLong},
		{"413 context type", 413, `{"error":{"type":"413_code"}}`, agent.ErrContextTooLong},
		{"400 other", 400, `{"error":{"code":"other"}}`, agent.ErrModelRequest},
		{"404", 404, ``, agent.ErrModelRequest},
		{"422", 422, ``, agent.ErrModelRequest},
		{"redirect", 307, ``, agent.ErrModelRequest},
		{"quota code on a 400 is not quota", 400, `{"error":{"code":"plan_used_up"}}`, agent.ErrModelRequest},
		{"context code on a 500 is not context", 500, `{"error":{"code":"too_long"}}`, agent.ErrModelUnavailable},
		{"event quota", 0, `{"error":{"code":"plan_used_up"}}`, agent.ErrModelQuota},
		{"event context", 0, `{"error":{"type":"too_long"}}`, agent.ErrContextTooLong},
		{"event other", 0, `{"error":{"type":"x"}}`, agent.ErrModelUnavailable},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			err := modeladapter.MapError(c.status, http.Header{}, []byte(c.body), s, now())
			if !errors.Is(err, c.want) {
				t.Fatalf("MapError(%d) = %v, want %v", c.status, err, c.want)
			}
		})
	}
}

// TestErrorMapping_IgnoresText: the text of the error object never decides
// the sentinel, and never goes into the error.
func TestErrorMapping_IgnoresText(t *testing.T) {
	t.Parallel()

	s := settings(t, []string{"plan_used_up"}, []string{"too_long"})
	body := `{"error":{"message":"plan_used_up too_long insufficient quota canary-text","type":"x"}}`

	for _, status := range []int{400, 429} {
		err := modeladapter.MapError(status, http.Header{}, []byte(body), s, now())
		if errors.Is(err, agent.ErrModelQuota) || errors.Is(err, agent.ErrContextTooLong) ||
			strings.Contains(err.Error(), "canary-text") {
			t.Fatalf("MapError(%d) = %v, want a result that ignores the text", status, err)
		}
	}
}

func TestWait_Forms_Table(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		header string
		value  string
		want   time.Duration
	}{
		{"seconds", "Retry-After", "7", 7 * time.Second},
		{"fractional seconds", "Retry-After", "1.5", 1500 * time.Millisecond},
		{"milliseconds by name", "X-Wait-Ms", "250", 250 * time.Millisecond},
		{"duration", "Retry-After", "6m0s", 6 * time.Minute},
		{"short duration", "Retry-After", "250ms", 250 * time.Millisecond},
		{"fractional duration", "Retry-After", "1.5s", 1500 * time.Millisecond},
		{"http date", "Retry-After", now().Add(30 * time.Second).Format(http.TimeFormat), 30 * time.Second},
		{"rfc 3339", "Retry-After", now().Add(45 * time.Second).Format(time.RFC3339), 45 * time.Second},
		{"past time", "Retry-After", now().Add(-time.Minute).Format(time.RFC3339), 0},
		{"negative", "Retry-After", "-5", 0},
		{"not a number", "Retry-After", "soon", 0},
		{"nan", "Retry-After", "NaN", 0},
		{"huge", "Retry-After", "1e30", 24 * time.Hour},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			h := http.Header{}
			h.Set(c.header, c.value)

			if got := modeladapter.ParseWait(h, []string{c.header}, now()); got != c.want {
				t.Fatalf("ParseWait(%q) = %v, want %v", c.value, got, c.want)
			}
		})
	}
}

func TestWait_FirstValueThatParses(t *testing.T) {
	t.Parallel()

	h := http.Header{}
	h.Set("X-Bad", "later")
	h.Set("X-Good", "3")
	h.Set("Retry-After", "9")

	got := modeladapter.ParseWait(h, []string{"X-Missing", "X-Bad", "X-Good", "Retry-After"}, now())
	if got != 3*time.Second {
		t.Fatalf("ParseWait() = %v, want 3s", got)
	}

	if got := modeladapter.ParseWait(h, nil, now()); got != 9*time.Second {
		t.Fatalf("ParseWait(default) = %v, want 9s from retry-after", got)
	}
}

// TestWait_AboveLimit: the adapter returns a wait above the limit as it is,
// so the loop can stop the run.
func TestWait_AboveLimit(t *testing.T) {
	t.Parallel()

	h := http.Header{}
	h.Set("Retry-After", "600")

	err := modeladapter.MapError(429, h, nil, settings(t, nil, nil), now())

	var rl agent.RateLimitError
	if !errors.As(err, &rl) || rl.RetryAfter <= modeladapter.MaxWait {
		t.Fatalf("MapError() = %v, want a RateLimitError above %v", err, modeladapter.MaxWait)
	}
}

func TestConversationKey_NoIdentity(t *testing.T) {
	t.Parallel()

	key := []byte("0123456789abcdef0123456789abcdef")
	run := agent.RunID("run-alice-acme-prod-7f3a")

	k := modeladapter.ConversationKey(key, run)

	if len(k) != 26 || k != strings.ToLower(k) {
		t.Fatalf("key %q, want 26 lower-case characters", k)
	}

	for _, part := range []string{"alice", "acme", "prod", "7f3a", "run"} {
		if strings.Contains(k, part) {
			t.Fatalf("key %q holds %q", k, part)
		}
	}

	if k != modeladapter.ConversationKey(key, run) || k == modeladapter.ConversationKey(key, "run-other") {
		t.Fatal("the key must be stable for a run and differ between runs")
	}

	if k == modeladapter.ConversationKey([]byte("another key of 32 bytes.........."), run) {
		t.Fatal("the key must depend on the key of the installation")
	}
}

// settings returns the settings of a valid connection with the quota and the
// context lists.
func settings(t *testing.T, quota, tooLong []string) agent.ModelSettings {
	t.Helper()

	doc := map[string]any{
		"version": 1, "format": "chat-completions", "baseURL": "https://models.example.com/v1", "model": "m",
		"auth":         map[string]any{"none": true},
		"outputTokens": map[string]any{"field": "max_tokens", "max": 10},
		"tools":        map[string]any{"choice": "auto", "parallel": "omit"},
		"errors":       map[string]any{"quota": quota, "contextTooLong": tooLong},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal() = %v", err)
	}

	spec, err := agent.ParseConnectionSpec(raw)
	if err != nil {
		t.Fatalf("ParseConnectionSpec() = %v", err)
	}

	return spec.Settings()
}

// TestClient_IgnoresProxyEnv: the client has no proxy, also when the
// environment names one for the host of the model.
func TestClient_IgnoresProxyEnv(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example.com:3128")
	t.Setenv("HTTP_PROXY", "http://proxy.example.com:3128")
	t.Setenv("https_proxy", "http://proxy.example.com:3128")
	t.Setenv("http_proxy", "http://proxy.example.com:3128")

	tr, ok := modeladapter.NewClient(modeladapter.NewDialGuard(egress.Allowlist{Hosts: nil, CIDRs: nil}, false)).
		Transport.(*http.Transport)
	if !ok {
		t.Fatal("the transport is not an http.Transport")
	}

	if tr.Proxy == nil {
		return
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://models.example.com/v1", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest() = %v", err)
	}

	if u, err := tr.Proxy(req); err != nil || u != nil {
		t.Fatalf("Proxy() = %v, %v, want no proxy", u, err)
	}
}
