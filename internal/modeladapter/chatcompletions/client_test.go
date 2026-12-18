package chatcompletions_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/internal/modeladapter"
	"opendustpan.org/opendustpan/internal/modeladapter/adaptertest"
	"opendustpan.org/opendustpan/internal/modeladapter/chatcompletions"
)

// fake is a server of the chat completions format. It keeps the last request.
type fake struct {
	srv *httptest.Server

	mu     sync.Mutex
	body   map[string]any
	raw    []byte
	header http.Header
	query  string
	hits   int
}

func newFake(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *fake {
	t.Helper()

	f := &fake{srv: nil, mu: sync.Mutex{}, body: nil, raw: nil, header: nil, query: "", hits: 0}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			raw = nil
		}

		var body map[string]any
		if json.Unmarshal(raw, &body) != nil {
			body = nil
		}

		f.mu.Lock()
		f.body, f.raw, f.header, f.query = body, raw, r.Header.Clone(), r.URL.RawQuery
		f.hits++
		f.mu.Unlock()

		handler(w, r)
	}))

	t.Cleanup(f.srv.Close)

	return f
}

func (f *fake) last() (map[string]any, http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.body, f.header
}

func reply(status int, headers map[string]string, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}

		w.WriteHeader(status)
		write(w, body)
	}
}

const textAnswer = `{"model":"served-model","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
"usage":{"prompt_tokens":120,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":100}}}`

const toolAnswer = `{"model":"served-model","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[
{"id":"call_1","type":"function","function":{"name":"describe_unit","arguments":"{\"unit\":\"pulumi:acme/web\"}"}}]},
"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":50,"completion_tokens":9}}`

func scenarioHandler(s agenttest.Scenario) func(http.ResponseWriter, *http.Request) {
	echo := `{"error":{"message":"bad request: canary-request-7f3a91","type":"invalid_request_error"}}`

	switch s {
	case agenttest.ScenarioText:
		return reply(200, nil, textAnswer)
	case agenttest.ScenarioToolCall:
		return reply(200, nil, toolAnswer)
	case agenttest.ScenarioRateLimited:
		return reply(429, map[string]string{"Retry-After": "7"}, echo)
	case agenttest.ScenarioUnavailable:
		return reply(503, nil, echo)
	case agenttest.ScenarioAuth:
		return reply(401, nil, echo)
	case agenttest.ScenarioBadRequest:
		return reply(400, nil, echo)
	case agenttest.ScenarioTooLong:
		return reply(400, nil, `{"error":{"code":"context_length_exceeded","message":"canary-request-7f3a91"}}`)
	case agenttest.ScenarioRefusal:
		return reply(
			200,
			nil,
			`{"choices":[{"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":"stop"}]}`,
		)
	case agenttest.ScenarioQuota:
		return reply(402, nil, echo)
	case agenttest.ScenarioHang:
		return func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	default:
		return reply(500, nil, "")
	}
}

func model(t *testing.T, f *fake, edit func(map[string]any)) *chatcompletions.Adapter {
	t.Helper()

	doc := adaptertest.Document(chatcompletions.Format, f.srv.URL+"/v1")
	doc["errors"] = map[string]any{
		"contextTooLong": []string{"context_length_exceeded"},
		"quota":          []string{"insufficient_quota"},
	}

	if edit != nil {
		edit(doc)
	}

	m, err := chatcompletions.New(adaptertest.Endpoint(t, doc))
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	return m
}

func TestModel_Conformance(t *testing.T) {
	t.Parallel()

	agenttest.RunModel(t, func(t *testing.T, s agenttest.Scenario) agent.Model {
		t.Helper()

		return model(t, newFake(t, scenarioHandler(s)), nil)
	})
}

func complete(t *testing.T, m agent.Model, edit func(*agent.ModelRequest)) (agent.ModelResponse, error) {
	t.Helper()

	req := agenttest.Request()
	if edit != nil {
		edit(&req)
	}

	return m.Complete(t.Context(), req)
}

func TestRequest_OutputTokenFields(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			f := newFake(t, reply(200, nil, textAnswer))
			m := model(t, f, func(d map[string]any) {
				d["outputTokens"] = map[string]any{"field": field, "max": 100}
			})

			if _, err := complete(t, m, nil); err != nil {
				t.Fatalf("Complete() = %v", err)
			}

			body, _ := f.last()
			if got, ok := body[field].(float64); !ok || got != 100 {
				t.Fatalf("body[%s] = %v, want the lower of 256 and 100", field, body[field])
			}

			if other := otherLimit(body, field); other != "" {
				t.Fatalf("body holds %s as well as %s", other, field)
			}
		})
	}
}

func TestRequest_ToolChoiceOmitAndParallel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		choice, par  string
		wantChoice   bool
		wantParallel any
	}{
		{"auto omit", "auto", "omit", true, nil},
		{"choice and parallel omitted", "omit", "omit", false, nil},
		{"auto on", "auto", "on", true, true},
		{"auto off", "auto", "off", true, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(t, reply(200, nil, textAnswer))
			m := model(
				t,
				f,
				func(d map[string]any) { d["tools"] = map[string]any{"choice": c.choice, "parallel": c.par} },
			)

			if _, err := complete(t, m, nil); err != nil {
				t.Fatalf("Complete() = %v", err)
			}

			body, _ := f.last()

			if _, has := body["tool_choice"]; has != c.wantChoice {
				t.Fatalf("tool_choice present = %v, want %v", has, c.wantChoice)
			}

			if got := body["parallel_tool_calls"]; got != c.wantParallel {
				t.Fatalf("parallel_tool_calls = %v, want %v", got, c.wantParallel)
			}
		})
	}
}

func TestRequest_NoSamplingField(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	if _, err := complete(t, model(t, f, nil), nil); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, _ := f.last()
	for _, k := range []string{"temperature", "top_p", "stream", "stream_options"} {
		if _, has := body[k]; has {
			t.Fatalf("body holds %s", k)
		}
	}
}

func TestConversationKey_Places(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, func(d map[string]any) {
		d["conversationKey"] = map[string]any{
			"headers": []string{"x-session-id"}, "bodyField": "metadata.session", "prefix": "conv_",
		}
	})

	run := func(id agent.RunID) (string, string) {
		if _, err := complete(t, m, func(r *agent.ModelRequest) { r.Conversation = id }); err != nil {
			t.Fatalf("Complete() = %v", err)
		}

		body, h := f.last()

		session := str(obj(body["metadata"])["session"])

		return h.Get("X-Session-Id"), session
	}

	h1, b1 := run("run-1")
	h2, b2 := run("run-1")
	h3, _ := run("run-2")

	if h1 == "" || h1 != b1 || !strings.HasPrefix(h1, "conv_") || len(h1) != len("conv_")+26 {
		t.Fatalf("key header %q body %q, want the same key conv_ + 26 characters", h1, b1)
	}

	if h1 != h2 || b1 != b2 || h1 == h3 {
		t.Fatalf("keys %q %q %q: want the same key for one conversation and another for the next", h1, h2, h3)
	}

	if strings.Contains(h1, "run-1") {
		t.Fatalf("key %q holds the run ID", h1)
	}
}

func TestConversationKey_NoPlaceNoKey(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	if _, err := complete(t, model(t, f, nil), func(r *agent.ModelRequest) { r.Conversation = "run-1" }); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if strings.Contains(string(f.raw), "run-1") || strings.Contains(strings.ToLower(string(f.raw)), "session") {
		t.Fatalf("body %s holds a key with no place named", f.raw)
	}
}

func TestNoEndUserField(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, func(d map[string]any) {
		d["conversationKey"] = map[string]any{"headers": []string{"x-session-id"}, "bodyField": "prompt_cache_key"}
	})

	if _, err := complete(t, m, func(r *agent.ModelRequest) { r.Conversation = "run-1" }); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, h := f.last()

	for _, k := range []string{"user", "safety_identifier"} {
		if _, has := body[k]; has {
			t.Fatalf("body holds the end-user field %s", k)
		}
	}

	if obj(body["metadata"])["user_id"] != nil {
		t.Fatal("body holds metadata.user_id")
	}

	for name := range h {
		if strings.Contains(strings.ToLower(name), "user-id") || strings.Contains(strings.ToLower(name), "email") {
			t.Fatalf("request holds the header %s", name)
		}
	}
}

func TestProviderFields_MergedNotOverwriting(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, func(d map[string]any) {
		d["providerFields"] = map[string]any{"reasoning": map[string]any{"effort": "high"}, "num_ctx": 8192}
	})

	if _, err := complete(t, m, nil); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, _ := f.last()

	if obj(body["reasoning"])["effort"] != "high" || body["num_ctx"] != float64(8192) {
		t.Fatalf("body = %v, want the provider fields", body)
	}

	if body["model"] != "test-model" {
		t.Fatalf("model = %v", body["model"])
	}
}

func TestCache_Breakpoints(t *testing.T) {
	t.Parallel()

	count := func(mode, ttl string) int {
		f := newFake(t, reply(200, nil, textAnswer))
		m := model(t, f, func(d map[string]any) { d["cache"] = map[string]any{"mode": mode, "ttl": ttl} })

		if _, err := complete(t, m, nil); err != nil {
			t.Fatalf("Complete() = %v", err)
		}

		return strings.Count(string(f.raw), "cache_control")
	}

	if n := count("none", ""); n != 0 {
		t.Fatalf("mode none: %d cache blocks", n)
	}

	if n := count("automatic", ""); n != 0 {
		t.Fatalf("mode automatic: %d cache blocks", n)
	}

	if n := count("breakpoints", "1h"); n != 3 {
		t.Fatalf("mode breakpoints: %d cache blocks, want 3", n)
	}
}

func TestUsage_CacheRead(t *testing.T) {
	t.Parallel()

	resp, err := complete(t, model(t, newFake(t, reply(200, nil, textAnswer)), nil), nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	want := agent.Usage{InputTokens: 20, OutputTokens: 7, CacheReadTokens: 100, CacheWriteTokens: 0}
	if resp.Usage != want || resp.Model != "served-model" {
		t.Fatalf("usage %+v model %q, want %+v", resp.Usage, resp.Model, want)
	}
}

func TestOpaque_RoundTripByteForByte(t *testing.T) {
	t.Parallel()

	reasoning := `[{"type":"reasoning.encrypted","data":"c2VjcmV0","extra":{"a":[1,2,3]}}]`
	answer := `{"choices":[{"message":{"role":"assistant","content":"hi","reasoning_details":` + reasoning + `},"finish_reason":"stop"}]}`

	f := newFake(t, reply(200, nil, answer))
	m := model(t, f, func(d map[string]any) { d["reasoning"] = map[string]any{"keep": []string{"reasoning_details"}} })

	resp, err := complete(t, m, nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if resp.Message.Parts[0].Kind != agent.PartOpaque || resp.Message.Parts[0].Opaque.Format != chatcompletions.Format {
		t.Fatalf("parts = %+v, want an opaque part first", resp.Message.Parts)
	}

	req := agenttest.Request()
	req.Messages = append(req.Messages, resp.Message,
		agent.Message{Role: agent.RoleUser, Parts: []agent.Part{agenttest.TextPart("go on")}})

	if _, err := m.Complete(t.Context(), req); err != nil {
		t.Fatalf("second Complete() = %v", err)
	}

	if !strings.Contains(string(f.raw), `"reasoning_details":`+reasoning) {
		t.Fatalf("second request does not hold the reasoning part byte for byte: %s", f.raw)
	}
}

func TestOpaque_OtherFormatDropped(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, nil)

	req := agenttest.Request()
	req.Messages = append(req.Messages, agent.Message{Role: agent.RoleAssistant, Parts: []agent.Part{
		{
			Kind: agent.PartOpaque, Text: "", Call: agent.ToolCall{ID: "", Name: "", Arguments: nil},
			Result: agent.ToolResult{CallID: "", Content: nil, IsError: false},
			Opaque: agent.OpaqueData{Format: "messages", Bytes: []byte(`{"path":"x","value":1}`)},
		},
		agenttest.TextPart("earlier"),
	}})

	if _, err := m.Complete(t.Context(), req); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if strings.Contains(string(f.raw), `"x":1`) {
		t.Fatalf("request holds a part of another format: %s", f.raw)
	}
}

func TestAdapter_OversizeAnswer(t *testing.T) {
	t.Parallel()

	big := `{"choices":[{"message":{"content":"` + strings.Repeat(
		"a",
		modeladapter.MaxBodyBytes,
	) + `"},"finish_reason":"stop"}]}`

	_, err := complete(t, model(t, newFake(t, reply(200, nil, big)), nil), nil)
	if !errors.Is(err, agent.ErrModelRequest) {
		t.Fatalf("Complete() = %v, want ErrModelRequest for an oversize answer", err)
	}
}

// TestAdapter_OversizeErrorBody: the client reads a bounded part of the body
// of a failed call. A server that sends a body with no end gets its
// connection closed.
func TestAdapter_OversizeErrorBody(t *testing.T) {
	t.Parallel()

	const total = 64 << 20

	written := make(chan int, 1)
	chunk := []byte(strings.Repeat("a", 32<<10))

	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)

		n := 0
		for n < total {
			k, err := w.Write(chunk)
			n += k

			if err != nil {
				break
			}
		}

		written <- n
	})

	_, err := complete(t, model(t, f, nil), nil)
	if !errors.Is(err, agent.ErrModelUnavailable) {
		t.Fatalf("Complete() = %v, want ErrModelUnavailable", err)
	}

	if n := <-written; n >= total {
		t.Fatalf("the client read the whole error body of %d bytes", n)
	}
}

func TestAdapter_UnknownStop(t *testing.T) {
	t.Parallel()

	body := `{"choices":[{"message":{"role":"assistant","content":"x"},"finish_reason":"brand_new_reason"}]}`

	_, err := complete(t, model(t, newFake(t, reply(200, nil, body)), nil), nil)
	if !errors.Is(err, agent.ErrModelRequest) {
		t.Fatalf("Complete() = %v, want ErrModelRequest for an unknown stop", err)
	}
}

func TestAdapter_Quota(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		status int
		body   string
	}{
		"402":                   {402, `{}`},
		"429 with a quota code": {429, `{"error":{"code":"insufficient_quota"}}`},
		"429 with a quota type": {429, `{"error":{"type":"insufficient_quota"}}`},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := complete(t, model(t, newFake(t, reply(c.status, nil, c.body)), nil), nil)
			if !errors.Is(err, agent.ErrModelQuota) || agent.Retryable(err) {
				t.Fatalf("Complete() = %v, want ErrModelQuota that stops the run", err)
			}
		})
	}
}

func TestAdapter_RequestID(t *testing.T) {
	t.Parallel()

	cases := map[string]string{"req-abc_123.4": "req-abc_123.4", "bad value\r\nX: y": ""}

	for in, want := range cases {
		t.Run(want, func(t *testing.T) {
			t.Parallel()

			f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["X-Request-Id"] = []string{strings.NewReplacer("\r", "", "\n", "").Replace(in)}
				write(w, textAnswer)
			})

			m := model(t, f, func(d map[string]any) { d["requestIDHeaders"] = []string{"x-request-id"} })

			resp, err := complete(t, m, nil)
			if err != nil {
				t.Fatalf("Complete() = %v", err)
			}

			wantID := want
			if strings.ContainsAny(in, " ") {
				wantID = ""
			}

			if resp.RequestID != wantID {
				t.Fatalf("RequestID = %q, want %q", resp.RequestID, wantID)
			}
		})
	}
}

func TestStream_BuildsOneAnswer(t *testing.T) {
	t.Parallel()

	sse := ": keep-alive\n\n" +
		`data: {"model":"s","choices":[{"delta":{"role":"assistant","reasoning_details":[{"index":0,"text":"th"}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"hel","reasoning_details":[{"index":0,"text":"ink"}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"lo","tool_calls":[{"index":0,"id":"c1","function":{"name":"describe_unit","arguments":"{\"unit\":"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"pulumi:acme/web\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":4}}` + "\n\n" +
		"data: [DONE]\n\n"

	f := newFake(t, reply(200, map[string]string{"Content-Type": "text/event-stream"}, sse))
	m := model(t, f, func(d map[string]any) {
		d["transport"] = "stream"
		d["reasoning"] = map[string]any{"keep": []string{"reasoning_details"}}
	})

	resp, err := complete(t, m, nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, _ := f.last()
	if !isTrue(body["stream"]) || !isTrue(obj(body["stream_options"])["include_usage"]) {
		t.Fatalf("body = %v, want stream with include_usage", body)
	}

	if resp.Stop != agent.StopToolUse || resp.Usage.OutputTokens != 4 || len(resp.Message.Parts) != 3 {
		t.Fatalf("resp = %+v, want one opaque, one text and one tool call", resp)
	}

	if got := string(resp.Message.Parts[0].Opaque.Bytes); !strings.Contains(got, `"text":"think"`) {
		t.Fatalf("opaque part = %s, want the merged deltas", got)
	}

	if resp.Message.Parts[1].Text != "hello" ||
		string(resp.Message.Parts[2].Call.Arguments) != `{"unit":"pulumi:acme/web"}` {
		t.Fatalf("parts = %+v", resp.Message.Parts)
	}
}

func TestStream_ErrorEventWithStatus200(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		event string
		want  error
	}{
		"quota":   {`{"error":{"code":"insufficient_quota"}}`, agent.ErrModelQuota},
		"context": {`{"error":{"code":"context_length_exceeded"}}`, agent.ErrContextTooLong},
		"other":   {`{"error":{"type":"server_error"}}`, agent.ErrModelUnavailable},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			m := model(
				t,
				newFake(t, reply(200, nil, "data: "+c.event+"\n\n")),
				func(d map[string]any) { d["transport"] = "stream" },
			)

			if _, err := complete(t, m, nil); !errors.Is(err, c.want) {
				t.Fatalf("Complete() = %v, want %v", err, c.want)
			}
		})
	}
}

func TestStream_BrokenStream(t *testing.T) {
	t.Parallel()

	sse := `data: {"choices":[{"delta":{"content":"hel"}}]}` + "\n\n"

	m := model(t, newFake(t, reply(200, nil, sse)), func(d map[string]any) { d["transport"] = "stream" })

	if _, err := complete(t, m, nil); !errors.Is(err, agent.ErrModelUnavailable) {
		t.Fatalf("Complete() = %v, want ErrModelUnavailable for a stream that ends early", err)
	}
}

func TestClient_StreamIdleTimeout(t *testing.T) {
	t.Parallel()

	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		write(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}

		<-r.Context().Done()
	})

	doc := adaptertest.Document(chatcompletions.Format, f.srv.URL+"/v1")
	doc["transport"] = "stream"

	ep := adaptertest.Endpoint(t, doc)
	ep.IdleTimeout = 150 * time.Millisecond

	m, err := chatcompletions.New(ep)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	if _, err := complete(t, m, nil); !errors.Is(err, agent.ErrModelUnavailable) {
		t.Fatalf("Complete() = %v, want ErrModelUnavailable", err)
	}
}

func TestClient_NoRedirect(t *testing.T) {
	t.Parallel()

	// The redirect points to the same server, so the dial guard does not
	// stop a client that follows it: only the redirect rule does.
	final := 0
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/final") {
			final++

			write(w, textAnswer)

			return
		}

		http.Redirect(w, r, "/v1/final", http.StatusTemporaryRedirect)
	})

	_, err := complete(t, model(t, f, nil), nil)
	if !errors.Is(err, agent.ErrModelRequest) {
		t.Fatalf("Complete() = %v, want ErrModelRequest for a redirect", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if final != 0 || f.hits != 1 {
		t.Fatalf("the client followed a redirect: %d final hits, %d hits", final, f.hits)
	}
}

func TestClient_DialGuardRefusesOtherPort(t *testing.T) {
	t.Parallel()

	allowed := newFake(t, reply(200, nil, textAnswer))
	other := newFake(t, reply(200, nil, textAnswer))

	// The guard allows the port of the first server only.
	doc := adaptertest.Document(chatcompletions.Format, allowed.srv.URL+"/v1")
	ep := adaptertest.Endpoint(t, doc)
	ep.Settings.BaseURL = other.srv.URL + "/v1"

	m, err := chatcompletions.New(ep)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	if _, err := complete(t, m, nil); !errors.Is(err, agent.ErrModelRequest) || other.hits != 0 {
		t.Fatalf("Complete() = %v hits %d, want a refusal before any request", err, other.hits)
	}
}

func TestAdapter_NoValueInLogOrError(t *testing.T) {
	t.Parallel()

	secretQuery := func(d map[string]any) {
		d["query"] = map[string]any{"api-key": map[string]any{"secret": "itm-test"}}
	}

	cases := map[string]agenttest.Scenario{
		"auth": agenttest.ScenarioAuth,
		"bad":  agenttest.ScenarioBadRequest,
		"down": agenttest.ScenarioUnavailable,
	}

	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(t, scenarioHandler(s))

			_, err := complete(t, model(t, f, secretQuery), nil)
			if err == nil || strings.Contains(err.Error(), adaptertest.Canary) {
				t.Fatalf("Complete() = %v, want an error with no credential", err)
			}

			_, h := f.last()
			if h.Get("Authorization") != "Bearer "+adaptertest.Canary ||
				f.query != "api-key="+adaptertest.Canary {
				t.Fatalf("the credential did not reach the server: header %q query %q", h.Get("Authorization"), f.query)
			}
		})
	}

	// A connection that cannot open also holds no value in its error.
	m := model(t, newFake(t, reply(200, nil, textAnswer)), secretQuery)
	f := newFake(t, reply(200, nil, textAnswer))
	f.srv.Close()

	doc := adaptertest.Document(chatcompletions.Format, f.srv.URL+"/v1")
	secretQuery(doc)

	closed, err := chatcompletions.New(adaptertest.Endpoint(t, doc))
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	_, err = complete(t, closed, nil)
	if err == nil || strings.Contains(err.Error(), adaptertest.Canary) || strings.Contains(err.Error(), "api-key") {
		t.Fatalf("Complete() = %v, want an error with no URL and no credential", err)
	}

	_ = m
}

func TestNew_WrongFormat(t *testing.T) {
	t.Parallel()

	doc := adaptertest.Document("messages", "http://127.0.0.1:1/v1")

	if _, err := chatcompletions.New(adaptertest.Endpoint(t, doc)); !errors.Is(err, agent.ErrFormatNotSupported) {
		t.Fatalf("New() = %v, want ErrFormatNotSupported", err)
	}
}

// write sends s to w. A test server ignores the failure, because the client
// reports it.
func write(w io.Writer, s string) {
	if _, err := io.WriteString(w, s); err != nil {
		return // The client reports a failed write.
	}
}

// obj returns v as an object, or nil.
func obj(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}

	return m
}

// str returns v as a string, or "".
func str(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}

	return s
}

// isTrue reports whether v is the boolean true.
func isTrue(v any) bool {
	b, ok := v.(bool)

	return ok && b
}

// otherLimit returns the name of an output token field of body other than
// field, or "".
func otherLimit(body map[string]any, field string) string {
	for _, name := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if _, has := body[name]; has && name != field {
			return name
		}
	}

	return ""
}

// TestAdapter_SecretWithControlCharacter: a value from a secret item that
// holds CR and LF never reaches the server, so it cannot split a header.
func TestAdapter_SecretWithControlCharacter(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	ep := adaptertest.Endpoint(t, adaptertest.Document(chatcompletions.Format, f.srv.URL+"/v1"))
	ep.Open = func(context.Context, agent.SecretRef) ([]byte, error) {
		return []byte("key\r\nX-Evil: 1"), nil
	}

	m, err := chatcompletions.New(ep)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	_, err = complete(t, m, nil)
	if !errors.Is(err, agent.ErrModelAuth) || strings.Contains(err.Error(), "X-Evil") {
		t.Fatalf("Complete() = %v, want ErrModelAuth that holds no value", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.hits != 0 {
		t.Fatalf("the server got %d requests, want none", f.hits)
	}
}

// TestNew_RefusesEndUserSettings: the adapter refuses settings that name an
// end user, also when they did not pass the parser of the document.
func TestNew_RefusesEndUserSettings(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*agent.ModelSettings){
		"body field": func(s *agent.ModelSettings) { s.ProviderFields = map[string]any{"user": "a@example.com"} },
		"header": func(s *agent.ModelSettings) {
			s.Headers = append(s.Headers, agent.SettingEntry{Name: "x-user-id", Value: "a", Secret: ""})
		},
	}

	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ep := adaptertest.Endpoint(t, adaptertest.Document(chatcompletions.Format, "http://127.0.0.1:1/v1"))
			edit(&ep.Settings)

			if _, err := chatcompletions.New(ep); !errors.Is(err, agent.ErrInvalid) {
				t.Fatalf("New() = %v, want ErrInvalid", err)
			}
		})
	}
}
