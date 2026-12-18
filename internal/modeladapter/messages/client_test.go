package messages_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/internal/modeladapter/adaptertest"
	"opendustpan.org/opendustpan/internal/modeladapter/messages"
)

type fake struct {
	srv *httptest.Server

	mu     sync.Mutex
	body   map[string]any
	raw    []byte
	header http.Header
}

func newFake(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *fake {
	t.Helper()

	f := &fake{srv: nil, mu: sync.Mutex{}, body: nil, raw: nil, header: nil}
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
		f.body, f.raw, f.header = body, raw, r.Header.Clone()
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

const textAnswer = `{"type":"message","model":"served-model","role":"assistant","content":[{"type":"text","text":"hello"}],
"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":7,"cache_read_input_tokens":100,"cache_creation_input_tokens":30}}`

const toolAnswer = `{"type":"message","model":"served-model","content":[{"type":"tool_use","id":"tu_1","name":"describe_unit",
"input":{"unit":"pulumi:acme/web"}}],"stop_reason":"tool_use","usage":{"input_tokens":50,"output_tokens":9}}`

func scenarioHandler(s agenttest.Scenario) func(http.ResponseWriter, *http.Request) {
	echo := `{"type":"error","error":{"type":"invalid_request_error","message":"canary-request-7f3a91"}}`

	switch s {
	case agenttest.ScenarioText:
		return reply(200, nil, textAnswer)
	case agenttest.ScenarioToolCall:
		return reply(200, nil, toolAnswer)
	case agenttest.ScenarioRateLimited:
		return reply(429, map[string]string{"retry-after": "7"}, echo)
	case agenttest.ScenarioUnavailable:
		return reply(529, nil, echo)
	case agenttest.ScenarioAuth:
		return reply(401, nil, echo)
	case agenttest.ScenarioBadRequest:
		return reply(400, nil, echo)
	case agenttest.ScenarioTooLong:
		return reply(
			400,
			nil,
			`{"type":"error","error":{"type":"request_too_large","message":"canary-request-7f3a91"}}`,
		)
	case agenttest.ScenarioRefusal:
		return reply(200, nil, `{"type":"message","content":[],"stop_reason":"refusal"}`)
	case agenttest.ScenarioQuota:
		return reply(402, nil, echo)
	case agenttest.ScenarioHang:
		return func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	default:
		return reply(500, nil, "")
	}
}

func model(t *testing.T, f *fake, edit func(map[string]any)) *messages.Adapter {
	t.Helper()

	doc := adaptertest.Document(messages.Format, f.srv.URL+"/v1")
	doc["errors"] = map[string]any{"contextTooLong": []string{"request_too_large"}, "quota": []string{"billing_error"}}

	if edit != nil {
		edit(doc)
	}

	m, err := messages.New(adaptertest.Endpoint(t, doc))
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	return m
}

func complete(t *testing.T, m agent.Model, edit func(*agent.ModelRequest)) (agent.ModelResponse, error) {
	t.Helper()

	req := agenttest.Request()
	if edit != nil {
		edit(&req)
	}

	return m.Complete(t.Context(), req)
}

func TestModel_Conformance(t *testing.T) {
	t.Parallel()

	agenttest.RunModel(t, func(t *testing.T, s agenttest.Scenario) agent.Model {
		t.Helper()

		return model(t, newFake(t, scenarioHandler(s)), nil)
	})
}

func TestRequest_Shape(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, func(d map[string]any) {
		d["outputTokens"] = map[string]any{"field": "max_tokens", "max": 100}
		d["tools"] = map[string]any{"choice": "auto", "parallel": "off"}
	})

	if _, err := complete(t, m, nil); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, h := f.last()

	if body["max_tokens"] != float64(100) || body["system"] != "You are a test." {
		t.Fatalf("body = %v", body)
	}

	choice := obj(body["tool_choice"])
	if choice["type"] != "auto" || !isTrue(choice["disable_parallel_tool_use"]) {
		t.Fatalf("tool_choice = %v, want auto with parallel off", choice)
	}

	if h.Get("Authorization") != "Bearer "+adaptertest.Canary {
		t.Fatalf("Authorization = %q", h.Get("Authorization"))
	}

	for _, k := range []string{"temperature", "top_p", "stream"} {
		if _, has := body[k]; has {
			t.Fatalf("body holds %s", k)
		}
	}
}

func TestRequest_ToolChoiceOmit(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, func(d map[string]any) { d["tools"] = map[string]any{"choice": "omit", "parallel": "omit"} })

	if _, err := complete(t, m, nil); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if body, _ := f.last(); body["tool_choice"] != nil {
		t.Fatalf("tool_choice = %v, want none", body["tool_choice"])
	}
}

func TestUsage_CacheReadAndWrite(t *testing.T) {
	t.Parallel()

	resp, err := complete(t, model(t, newFake(t, reply(200, nil, textAnswer)), nil), nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	want := agent.Usage{InputTokens: 20, OutputTokens: 7, CacheReadTokens: 100, CacheWriteTokens: 30}
	if resp.Usage != want {
		t.Fatalf("usage %+v, want %+v", resp.Usage, want)
	}
}

func TestCache_Breakpoints(t *testing.T) {
	t.Parallel()

	count := func(mode string) int {
		f := newFake(t, reply(200, nil, textAnswer))
		m := model(t, f, func(d map[string]any) { d["cache"] = map[string]any{"mode": mode, "ttl": "5m"} })

		if _, err := complete(t, m, nil); err != nil {
			t.Fatalf("Complete() = %v", err)
		}

		return strings.Count(string(f.raw), "cache_control")
	}

	for mode, want := range map[string]int{"none": 0, "automatic": 0, "breakpoints": 3} {
		if got := count(mode); got != want {
			t.Fatalf("mode %s: %d cache blocks, want %d", mode, got, want)
		}
	}
}

func TestConversationKey_AndNoEndUserField(t *testing.T) {
	t.Parallel()

	f := newFake(t, reply(200, nil, textAnswer))
	m := model(t, f, func(d map[string]any) {
		d["conversationKey"] = map[string]any{"headers": []string{"x-session-id"}, "bodyField": "metadata.session"}
	})

	if _, err := complete(t, m, func(r *agent.ModelRequest) { r.Conversation = "run-1" }); err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, h := f.last()
	md := obj(body["metadata"])

	if key := h.Get("X-Session-Id"); len(key) != 26 || md["session"] != key {
		t.Fatalf("header %q body %v, want one key of 26 characters in both places", key, md)
	}

	if md["user_id"] != nil || body["user"] != nil {
		t.Fatalf("body holds an end-user field: %v", body)
	}
}

func TestOpaque_BlockRoundTripByteForByte(t *testing.T) {
	t.Parallel()

	block := `{"type":"thinking","thinking":"hm","signature":"c2ln"}`
	answer := `{"content":[` + block + `,{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`

	f := newFake(t, reply(200, nil, answer))
	m := model(t, f, func(d map[string]any) { d["reasoning"] = map[string]any{"keep": []string{"thinking"}} })

	resp, err := complete(t, m, nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	if p := resp.Message.Parts[0]; p.Kind != agent.PartOpaque || string(p.Opaque.Bytes) != block {
		t.Fatalf("parts = %+v, want the block as an opaque part", resp.Message.Parts)
	}

	req := agenttest.Request()
	req.Messages = append(req.Messages, resp.Message,
		agent.Message{Role: agent.RoleUser, Parts: []agent.Part{agenttest.TextPart("go on")}})

	if _, err := m.Complete(t.Context(), req); err != nil {
		t.Fatalf("second Complete() = %v", err)
	}

	if !strings.Contains(string(f.raw), block) {
		t.Fatalf("second request does not hold the block byte for byte: %s", f.raw)
	}
}

func TestOpaque_NotKeptWithEmptyList(t *testing.T) {
	t.Parallel()

	answer := `{"content":[{"type":"thinking","thinking":"hm","signature":"c2ln"},{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`

	resp, err := complete(t, model(t, newFake(t, reply(200, nil, answer)), nil), nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	for _, p := range resp.Message.Parts {
		if p.Kind == agent.PartOpaque {
			t.Fatalf("parts = %+v, want no opaque part with an empty keep list", resp.Message.Parts)
		}
	}
}

func TestAdapter_UnknownStopAndRefusal(t *testing.T) {
	t.Parallel()

	_, err := complete(
		t,
		model(
			t,
			newFake(t, reply(200, nil, `{"content":[{"type":"text","text":"x"}],"stop_reason":"new_reason"}`)),
			nil,
		),
		nil,
	)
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
		"429 with a quota type": {429, `{"type":"error","error":{"type":"billing_error"}}`},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := complete(t, model(t, newFake(t, reply(c.status, nil, c.body)), nil), nil)
			if !errors.Is(err, agent.ErrModelQuota) {
				t.Fatalf("Complete() = %v, want ErrModelQuota", err)
			}
		})
	}
}

func TestStream_BuildsOneAnswer(t *testing.T) {
	t.Parallel()

	sse := "event: message_start\n" + `data: {"type":"message_start","message":{"model":"s","usage":{"input_tokens":10,"cache_read_input_tokens":4}}}` + "\n\n" +
		": ping\n\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"th"}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"ink"}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sg"}}` + "\n\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"describe_unit","input":{}}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"unit\":"}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"pulumi:acme/web\"}"}}` + "\n\n" +
		`data: {"type":"content_block_stop","index":1}` + "\n\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}` + "\n\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	f := newFake(t, reply(200, nil, sse))
	m := model(t, f, func(d map[string]any) {
		d["transport"] = "stream"
		d["reasoning"] = map[string]any{"keep": []string{"thinking"}}
	})

	resp, err := complete(t, m, nil)
	if err != nil {
		t.Fatalf("Complete() = %v", err)
	}

	body, _ := f.last()
	if !isTrue(body["stream"]) {
		t.Fatalf("body = %v, want stream", body)
	}

	if resp.Stop != agent.StopToolUse || resp.Usage.OutputTokens != 9 || resp.Usage.CacheReadTokens != 4 ||
		len(resp.Message.Parts) != 2 {
		t.Fatalf("resp = %+v", resp)
	}

	var blk map[string]string

	err = json.Unmarshal(resp.Message.Parts[0].Opaque.Bytes, &blk)
	if err != nil || blk["thinking"] != "think" ||
		blk["signature"] != "sg" {
		t.Fatalf("opaque = %s (%v), want the merged block", resp.Message.Parts[0].Opaque.Bytes, err)
	}

	if string(resp.Message.Parts[1].Call.Arguments) != `{"unit":"pulumi:acme/web"}` {
		t.Fatalf("call = %+v", resp.Message.Parts[1].Call)
	}
}

func TestStream_ErrorEventWithStatus200(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		event string
		want  error
	}{
		"overloaded": {`{"type":"error","error":{"type":"overloaded_error"}}`, agent.ErrModelUnavailable},
		"quota":      {`{"type":"error","error":{"type":"billing_error"}}`, agent.ErrModelQuota},
		"context":    {`{"type":"error","error":{"type":"request_too_large"}}`, agent.ErrContextTooLong},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			m := model(
				t,
				newFake(t, reply(200, nil, "event: error\ndata: "+c.event+"\n\n")),
				func(d map[string]any) { d["transport"] = "stream" },
			)

			if _, err := complete(t, m, nil); !errors.Is(err, c.want) {
				t.Fatalf("Complete() = %v, want %v", err, c.want)
			}
		})
	}
}

func TestNew_WrongFormat(t *testing.T) {
	t.Parallel()

	doc := adaptertest.Document("chat-completions", "http://127.0.0.1:1/v1")

	if _, err := messages.New(adaptertest.Endpoint(t, doc)); !errors.Is(err, agent.ErrFormatNotSupported) {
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

// isTrue reports whether v is the boolean true.
func isTrue(v any) bool {
	b, ok := v.(bool)

	return ok && b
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

			ep := adaptertest.Endpoint(t, adaptertest.Document(messages.Format, "http://127.0.0.1:1/v1"))
			edit(&ep.Settings)

			if _, err := messages.New(ep); !errors.Is(err, agent.ErrInvalid) {
				t.Fatalf("New() = %v, want ErrInvalid", err)
			}
		})
	}
}
