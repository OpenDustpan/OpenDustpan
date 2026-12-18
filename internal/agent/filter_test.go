package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/internal/modeladapter"
)

const (
	canary = "sample-needle"
	marker = "[removed: secret-like text]"
)

func checkScan(t *testing.T, f agent.SecretFilter, input, want string, count int) {
	t.Helper()
	got, n := f.Filter(input)
	if got != want || n != count {
		t.Fatalf("filter mismatch, got %d removals, want %d", n, count)
	}
}

func TestFilter_ExactValue_Table(t *testing.T) {
	t.Parallel()
	v := [][]byte{
		[]byte(canary),
		[]byte("1234567"),
		[]byte("12345678"),
		nil,
		[]byte("abcdefgh"),
		[]byte("efghijkl"),
		[]byte("abababab"),
		[]byte(canary),
		[]byte("sample-n"),
	}
	f := agent.NewSecretFilter(v)
	clear(v[0])
	clear(v[2])
	clear(v)
	checkScan(t, f, canary+" x "+canary+" "+canary, marker+" x "+marker+" "+marker, 3)
	checkScan(t, f, "1234567 12345678", "1234567 "+marker, 1)
	checkScan(t, f, "abcdefghijkl", marker, 1)
	checkScan(t, f, "ababababab", marker, 1)
	checkScan(t, f, "password=sample-needle", marker, 1)
	checkScan(t, agent.NewSecretFilter([][]byte{[]byte("demo trailing")}), "token=demo trailing", marker, 1)
	checkScan(t, f, canary+canary, marker+marker, 2)
}

func TestFilter_Patterns_Corpus(t *testing.T) {
	t.Parallel()
	for i, s := range []string{
		"sk-" + "demo_value", "ghp_" + "demo", "github_pat_" + "demo", "AKIA" + strings.Repeat("X", 16), "xoxb-" + "demo",
		"-----BEGIN RSA PRIVATE KEY-----\r\nexample\n-----END RSA PRIVATE KEY-----",
		"eyJ" + "abc.efg.hij", "AUTHORIZATION: Basic ZGVtbw==", "Bearer demo", "Password = \"two words\"", "secret='some text'", "Token=example",
	} {
		t.Run(string(rune('A'+i)), func(t *testing.T) {
			t.Parallel()
			checkScan(t, agent.SecretFilter{}, "left "+s+" right", "left "+marker+" right", 1)
		})
	}
	checkScan(t, agent.SecretFilter{}, "Bearer password=\"two words\"", marker, 1)
	checkScan(t, agent.SecretFilter{}, "secret=abc&token=def", marker+"&"+marker, 2)
}

func TestFilter_KeepsIDsCorpus(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"urn:pulumi:dev::web::aws:s3/bucket:Bucket::assets", "i-0123456789abcdef0", "sv-0123456789abcdef", "sha256:" + strings.Repeat("7d1e", 16), "123456789", marker} {
		checkScan(t, agent.SecretFilter{}, s, s, 0)
	}
}

func TestFilter_OversizeFailsClosed(t *testing.T) {
	t.Parallel()
	s := strings.Repeat("é", 2<<20)
	checkScan(t, agent.SecretFilter{}, s, s, 0)
	checkScan(t, agent.SecretFilter{}, s+"x", marker, 1)
}

func TestFilter_NoSlowPath(t *testing.T) {
	t.Parallel()
	s := strings.Repeat("-----BEGIN PRIVATE KEY-----\n", 20000)
	checkScan(t, agent.SecretFilter{}, s, marker, 1)
	f := agent.NewSecretFilter([][]byte{[]byte(strings.Repeat("a", 4096) + "b")})
	s = strings.Repeat("a", 1<<20)
	checkScan(t, f, s, s, 0)
}

func TestFilter_NoOffSwitch(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[agent.SecretFilter]()
	for field := range typ.Fields() {
		if field.IsExported() {
			t.Fatal("exported filter field")
		}
	}
	if reflect.TypeOf(agent.NewSecretFilter).NumIn() != 1 || reflect.TypeOf(agent.FilterModel).NumIn() != 2 {
		t.Fatal("unexpected filter option")
	}
	checkScan(t, agent.SecretFilter{}, "token=demo", marker, 1)
}

type filterSpy struct {
	req   agent.ModelRequest
	resp  agent.ModelResponse
	calls int
	err   error
}

func (s *filterSpy) Info() agent.ModelInfo { return agent.ModelInfo{Provider: "test", Model: "demo"} }

func (s *filterSpy) Complete(_ context.Context, req agent.ModelRequest) (agent.ModelResponse, error) {
	s.calls++
	s.req = req
	return s.resp, s.err
}

func wrapSpy(s *filterSpy) agent.FilteredModel {
	return agent.FilterModel(s, agent.NewSecretFilter([][]byte{[]byte(canary)}))
}

func TestFilterModel_PromptAndToolResult(t *testing.T) {
	t.Parallel()
	var spy filterSpy
	var m agent.Model = wrapSpy(&spy)
	req := agenttest.Request()
	req.System = canary
	req.Messages[0].Parts[0].Text = canary
	var result agent.Part
	result.Kind = agent.PartToolResult
	result.Result = agent.ToolResult{
		CallID:  "example",
		Content: json.RawMessage("{\"a\":[\"sample-\\u006eeedle\"]}"),
		IsError: false,
	}
	req.Messages = append(req.Messages, agent.Message{Role: agent.RoleTool, Parts: []agent.Part{result}})
	_, err := m.Complete(t.Context(), req)
	if err != nil || spy.calls != 1 || m.Info() != spy.Info() {
		t.Fatal("wrong model call")
	}
	if spy.req.System != marker || spy.req.Messages[0].Parts[0].Text != marker {
		t.Fatal("unfiltered prompt")
	}
	got := spy.req.Messages[1].Parts[0].Result
	if string(got.Content) != "{\"a\":[\""+marker+"\"]}" || got.CallID != "example" {
		t.Fatal("tool result mismatch")
	}
	if req.Messages[0].Parts[0].Text != canary ||
		!bytes.Equal(req.Messages[1].Parts[0].Result.Content, result.Result.Content) {
		t.Fatal("request changed")
	}
}

func filterAnswer(t *testing.T, parts ...agent.Part) []agent.Part {
	t.Helper()
	var spy filterSpy
	spy.resp = modeladapter.Response(parts, agent.StopEnd, usage(1, 2, 3, 4), "demo")
	spy.resp.RequestID = "id"
	got, err := wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
	if err != nil || got.Usage != spy.resp.Usage || got.Stop != spy.resp.Stop || got.Model != "demo" ||
		got.RequestID != "id" ||
		len(got.Message.Parts) != len(parts) {
		t.Fatal("answer metadata changed")
	}
	return got.Message.Parts
}

func TestFilter_CanaryInAnswer(t *testing.T) {
	t.Parallel()
	parts := []agent.Part{modeladapter.TextPart(canary)}
	if filterAnswer(t, parts...)[0].Text != marker || parts[0].Text != canary {
		t.Fatal("answer mismatch")
	}
}

func TestFilter_CanaryInToolArgs(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage("{\"" + canary + "\":[\"token=demo\",\"sample-\\u006eeedle\",1234567890123456789]}")
	p := modeladapter.ToolCallPart("id", "read", raw)
	got := filterAnswer(t, p)[0].Call
	if string(got.Arguments) != "{\""+marker+"\":[\""+marker+"\",\""+marker+"\",1234567890123456789]}" ||
		got.ID != "id" ||
		got.Name != "read" ||
		!bytes.Contains(raw, []byte(canary)) {
		t.Fatal("tool arguments mismatch")
	}
}

func TestFilter_CanaryInReasoning(t *testing.T) {
	t.Parallel()
	// A readable copy is text. The port has no separate reasoning kind.
	got := filterAnswer(t, modeladapter.OpaquePart("test", []byte(canary)), modeladapter.TextPart("thought "+canary))
	if got[1].Text != "thought "+marker {
		t.Fatal("readable reasoning mismatch")
	}
}

func TestFilter_OpaqueUnchanged(t *testing.T) {
	t.Parallel()
	p := modeladapter.OpaquePart("test", []byte(canary))
	var spy filterSpy
	spy.resp.Message.Parts = []agent.Part{p}
	req := agenttest.Request()
	req.Messages = append(req.Messages, agent.Message{Role: agent.RoleAssistant, Parts: []agent.Part{p}})
	got, err := wrapSpy(&spy).Complete(t.Context(), req)
	if err != nil || !reflect.DeepEqual(got.Message.Parts, []agent.Part{p}) ||
		!reflect.DeepEqual(spy.req.Messages[1].Parts, []agent.Part{p}) {
		t.Fatal("opaque part changed or copied to text")
	}
	got.Message.Parts[0].Opaque.Bytes[0] = 0
	spy.req.Messages[1].Parts[0].Opaque.Bytes[1] = 0
	if string(p.Opaque.Bytes) != canary {
		t.Fatal("opaque storage shared")
	}
}

func exactError(got, want error) bool {
	return got != nil && errors.Is(got, want) && got.Error() == want.Error()
}

func TestFilterModel_Refusal(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"{", "{} {}", string([]byte{'"', 255, '"'}), ""} {
		var spy filterSpy
		req := agenttest.Request()
		req.Messages[0].Role = agent.RoleAssistant
		req.Messages[0].Parts = []agent.Part{modeladapter.ToolCallPart("id", "read", []byte(raw))}
		got, err := wrapSpy(&spy).Complete(t.Context(), req)
		if !exactError(err, agent.ErrInvalid) || spy.calls != 0 || !reflect.ValueOf(got).IsZero() {
			t.Fatal("invalid request reached model")
		}
	}
	var spy filterSpy
	spy.resp.Message.Parts = []agent.Part{modeladapter.TextPart(canary)}
	spy.err = fmt.Errorf("%w: %s", agent.ErrModelAuth, canary)
	got, err := wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
	if !exactError(err, agent.ErrModelAuth) || spy.calls != 1 || !reflect.ValueOf(got).IsZero() {
		t.Fatal("provider failure exposed an answer")
	}
}

func TestCheckNoSecretValue_Table(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ field, extra, value string }{
		{"headers", "\"headers\":{\"X-Note\":{\"value\":\"before sample-needle\"}}", canary},
		{"query", "\"query\":{\"q\":{\"value\":\"tiny\"}}", "tiny"},
		{"providerFields", "\"providerFields\":{\"items\":[{\"note\":\"sample-\\u006eeedle\"}]}", canary},
		{"providerFields", "\"providerFields\":{\"sample-needle\":true}", canary},
		{"model", "", "example-model"},
		{"headers", "\"headers\":{\"X-Note\":{\"value\":\"token=demo\"}}", ""},
	} {
		raw := validDocument()
		if tc.extra != "" {
			raw = strings.Replace(raw, "{", "{"+tc.extra+",", 1)
		}
		spec, err := agent.ParseConnectionSpec([]byte(raw))
		if err != nil {
			t.Fatalf("invalid fixture for %s", tc.field)
		}
		err = agent.CheckNoSecretValue(spec, [][]byte{[]byte(tc.value)})
		if err == nil || !errors.Is(err, agent.ErrPlainSecret) ||
			err.Error() != agent.ErrPlainSecret.Error()+": "+tc.field+": store the value as a secret item" {
			t.Fatalf("wrong refusal for %s", tc.field)
		}
	}
	safe := mustParseValidSpec(t, validDocument())
	if err := agent.CheckNoSecretValue(safe, [][]byte{nil, []byte(canary)}); err != nil {
		t.Fatal("safe document refused")
	}
	var empty agent.ConnectionSpec
	if !errors.Is(agent.CheckNoSecretValue(empty, nil), agent.ErrConnectionInvalid) {
		t.Fatal("unparsed document accepted")
	}
}

func TestFilterModel_BeforeDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*agent.ModelRequest)
	}{
		{"messages", func(r *agent.ModelRequest) { r.Messages = nil }},
		{"limit", func(r *agent.ModelRequest) { r.MaxOutputTokens = 0 }},
		{"kind", func(r *agent.ModelRequest) { r.Messages[0].Parts[0].Kind = "unknown" }},
		{"result", func(r *agent.ModelRequest) {
			r.Messages[0].Role = agent.RoleTool
			p := &r.Messages[0].Parts[0]
			p.Kind = agent.PartToolResult
			p.Text = ""
			p.Result.CallID = "id"
			p.Result.Content = []byte("{")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var spy filterSpy
			req := agenttest.Request()
			tc.change(&req)
			got, err := wrapSpy(&spy).Complete(t.Context(), req)
			if !exactError(err, agent.ErrInvalid) || spy.calls != 0 || !reflect.ValueOf(got).IsZero() {
				t.Fatal("invalid call was not refused")
			}
		})
	}
	var spy filterSpy
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := wrapSpy(&spy).Complete(ctx, agenttest.Request())
	if !exactError(err, context.Canceled) || spy.calls != 0 || !reflect.ValueOf(got).IsZero() {
		t.Fatal("canceled call reached model")
	}
}

func TestFilterModel_BadAnswer(t *testing.T) {
	t.Parallel()
	var spy filterSpy
	spy.resp = modeladapter.Response(
		[]agent.Part{modeladapter.ToolCallPart("id", "read", []byte("{"))},
		agent.StopToolUse,
		usage(1, 2, 3, 4),
		"demo",
	)
	got, err := wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
	if !exactError(err, agent.ErrModelUnavailable) || spy.calls != 1 || !reflect.ValueOf(got).IsZero() {
		t.Fatal("malformed answer exposed metadata")
	}
	spy.err = agent.RateLimitError{RetryAfter: 123}
	_, err = wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
	if !exactError(err, spy.err) {
		t.Fatal("retry delay changed")
	}
}

func TestFilterModel_JSON(t *testing.T) {
	t.Parallel()
	var spy filterSpy
	req := agenttest.Request()
	args := json.RawMessage("{\"a\":12345678,\"b\":\"ok\"}")
	req.Messages = append(
		req.Messages,
		agent.Message{Role: agent.RoleAssistant, Parts: []agent.Part{modeladapter.ToolCallPart("id", "read", args)}},
	)
	spy.resp.Message.Parts = []agent.Part{modeladapter.ToolCallPart("id", "read", args)}
	m := agent.FilterModel(&spy, agent.NewSecretFilter([][]byte{[]byte("12345678")}))
	got, err := m.Complete(t.Context(), req)
	if err != nil {
		t.Fatal("valid JSON refused")
	}
	want := "{\"a\":\"" + marker + "\",\"b\":\"ok\"}"
	if string(spy.req.Messages[1].Parts[0].Call.Arguments) != want ||
		string(got.Message.Parts[0].Call.Arguments) != want {
		t.Fatal("numeric value escaped the filter")
	}
	spy.resp.Message.Parts[0].Call.Arguments = []byte("\"" + strings.Repeat("x", 4<<20) + "\"")
	got, err = m.Complete(t.Context(), req)
	if err != nil || string(got.Message.Parts[0].Call.Arguments) != "\""+marker+"\"" {
		t.Fatal("oversize JSON was not replaced")
	}
}

func TestFilterModel_Zero(t *testing.T) {
	t.Parallel()
	var m agent.FilteredModel
	got, err := m.Complete(t.Context(), agenttest.Request())
	if !exactError(err, agent.ErrInvalid) || !reflect.ValueOf(got).IsZero() || !reflect.ValueOf(m.Info()).IsZero() {
		t.Fatal("empty model accepted")
	}
}

func TestFilterModel_Identifiers(t *testing.T) {
	t.Parallel()
	call := func(id, name string) agent.Part {
		return modeladapter.ToolCallPart(id, name, json.RawMessage("{}"))
	}
	var result agent.Part
	result.Kind = agent.PartToolResult
	result.Result = agent.ToolResult{CallID: canary, Content: json.RawMessage("{}"), IsError: false}
	for _, tc := range []struct {
		name string
		part agent.Part
	}{
		{"call id", call("id-"+canary, "read")},
		{"tool name", call("id", "read-"+canary)},
		{"result call id", result},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var spy filterSpy
			req := agenttest.Request()
			req.Messages = append(req.Messages, agent.Message{Role: agent.RoleAssistant, Parts: []agent.Part{tc.part}})
			got, err := wrapSpy(&spy).Complete(t.Context(), req)
			if !exactError(err, agent.ErrInvalid) || spy.calls != 0 || !reflect.ValueOf(got).IsZero() {
				t.Fatal("request with a secret in an identifier reached the model")
			}
			spy.resp.Message.Parts = []agent.Part{tc.part}
			got, err = wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
			if !exactError(err, agent.ErrModelUnavailable) || spy.calls != 1 || !reflect.ValueOf(got).IsZero() {
				t.Fatal("answer with a secret in an identifier reached the caller")
			}
		})
	}
}

func TestFilterModel_AnswerMetadata(t *testing.T) {
	t.Parallel()
	var spy filterSpy
	spy.resp = modeladapter.Response(
		[]agent.Part{modeladapter.TextPart("ok")},
		agent.StopEnd,
		usage(1, 2, 3, 4),
		canary,
	)
	spy.resp.RequestID = "req-" + canary
	got, err := wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
	if err != nil || got.Model != marker || got.RequestID != "req-"+marker {
		t.Fatal("answer metadata kept the secret")
	}
}

// errProviderText is a provider failure of a kind that the wrapper does not know.
var errProviderText = errors.New("provider said")

func TestFilterModel_UnknownErrorHidesText(t *testing.T) {
	t.Parallel()
	var spy filterSpy
	spy.err = fmt.Errorf("%w: %s", errProviderText, canary)
	got, err := wrapSpy(&spy).Complete(t.Context(), agenttest.Request())
	if !exactError(err, agent.ErrModelUnavailable) || strings.Contains(err.Error(), canary) ||
		!reflect.ValueOf(got).IsZero() {
		t.Fatal("unknown provider failure exposed its text")
	}
}

func TestCheckNoSecretValue_Number(t *testing.T) {
	t.Parallel()
	raw := strings.Replace(validDocument(), "{", "{\"providerFields\":{\"n\":12345678},", 1)
	spec, err := agent.ParseConnectionSpec([]byte(raw))
	if err != nil {
		t.Fatal("invalid fixture")
	}
	err = agent.CheckNoSecretValue(spec, [][]byte{[]byte("12345678")})
	if !errors.Is(err, agent.ErrPlainSecret) {
		t.Fatal("numeric secret value accepted")
	}
}
