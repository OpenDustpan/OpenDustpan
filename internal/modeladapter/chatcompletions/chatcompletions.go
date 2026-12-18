// Package chatcompletions is the adapter of the model port for servers that
// speak the chat completions format. One adapter serves every server of the
// format: a difference between servers is a field of the connection
// document, and no code path names a provider or a host.
package chatcompletions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
	"opendustpan.org/opendustpan/internal/modeladapter/ownedpath"
)

// Format is the name of the format in a connection document.
const Format = "chat-completions"

const (
	path       = "/chat/completions"
	transport  = "stream"
	keyFunc    = "function"
	keyToolID  = "tool_call_id"
	keyCache   = "cache_control"
	keyTools   = "tools"
	keyMessage = "messages"
)

// Adapter implements agent.Model for the chat completions format.
type Adapter struct {
	ep *modeladapter.Endpoint
}

// New returns the adapter for the endpoint. The endpoint holds the settings
// of the connection. New sets the path and the Accept header on its own
// copy.
func New(ep *modeladapter.Endpoint) (*Adapter, error) {
	if err := modeladapter.CheckEndpoint(ep); err != nil {
		return nil, fmt.Errorf("adapter %s: %w", Format, err)
	}

	if ep.Settings.Format != Format {
		return nil, fmt.Errorf("%w: %q", agent.ErrFormatNotSupported, ep.Settings.Format)
	}

	own := *ep
	if own.Log == nil {
		own.Log = slog.New(slog.DiscardHandler)
	}

	own.Path = path
	own.Accept = "application/json"

	if own.Settings.Transport == transport {
		own.Accept = "text/event-stream"
	}

	return &Adapter{ep: &own}, nil
}

// Info names the format and the model of the connection, not a provider.
func (a *Adapter) Info() agent.ModelInfo {
	return agent.ModelInfo{Provider: Format, Model: a.ep.Settings.Model}
}

// Complete sends the request and returns the whole answer.
func (a *Adapter) Complete(ctx context.Context, req agent.ModelRequest) (agent.ModelResponse, error) {
	if err := modeladapter.Validate(req); err != nil {
		return agent.ModelResponse{}, err
	}

	body, err := a.body(req)
	if err != nil {
		return agent.ModelResponse{}, err
	}

	reply, err := a.ep.Do(ctx, req.Conversation, body)
	if err != nil {
		return agent.ModelResponse{}, fmt.Errorf("model call: %w", err)
	}

	var ans answer

	if a.ep.Settings.Transport == transport {
		ans, err = a.readStream(ctx, reply.Body)
	} else {
		ans, err = a.readWhole(ctx, reply.Body)
	}

	if err != nil {
		return agent.ModelResponse{}, err
	}

	resp, err := a.response(ans)
	if err != nil {
		return agent.ModelResponse{}, err
	}

	resp.RequestID = reply.RequestID

	return resp, nil
}

// body builds the request body. It is a map, so encoding/json writes the
// keys in sorted order and the bytes of the prefix stay the same between
// requests.
func (a *Adapter) body(req agent.ModelRequest) ([]byte, error) {
	s := a.ep.Settings

	msgs := make([]any, 0, len(req.Messages)+1)

	if req.System != "" {
		msgs = append(msgs, systemMessage(req.System, s))
	}

	for i := range req.Messages {
		msgs = append(msgs, a.messages(req.Messages[i])...)
	}

	if modeladapter.Breakpoints(s) {
		markLast(msgs, s)
	}

	body := map[string]any{"model": s.Model, keyMessage: msgs}
	body[s.OutputField] = modeladapter.OutputLimit(req, s)

	addToolFields(body, req, s)

	if s.Transport == transport {
		body[modeladapter.KeyStream] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}

	if key := a.ep.ConversationKey(req.Conversation); key != "" && s.KeyBodyField != "" {
		if err := ownedpath.Set(body, s.KeyBodyField, key); err != nil {
			return nil, fmt.Errorf("%w: the conversation key field is not valid", agent.ErrModelRequest)
		}
	}

	// The merge comes last and never writes over a value above.
	ownedpath.Merge(body, s.ProviderFields)

	out, err := modeladapter.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w: the request does not encode", agent.ErrModelRequest)
	}

	return out, nil
}

func addToolFields(body map[string]any, req agent.ModelRequest, s agent.ModelSettings) {
	if len(req.Tools) == 0 {
		return
	}

	body[keyTools] = tools(req.Tools, s)

	if s.ToolChoice == "auto" {
		body["tool_choice"] = "auto"
	}

	switch s.ToolParallel {
	case "on":
		body["parallel_tool_calls"] = true
	case "off":
		body["parallel_tool_calls"] = false
	default:
	}
}

func systemMessage(text string, s agent.ModelSettings) map[string]any {
	if !modeladapter.Breakpoints(s) {
		return map[string]any{modeladapter.KeyRole: "system", modeladapter.KeyContent: text}
	}

	return map[string]any{modeladapter.KeyRole: "system", modeladapter.KeyContent: []any{map[string]any{
		modeladapter.KeyType: modeladapter.KeyText, modeladapter.KeyText: text, keyCache: modeladapter.CacheControl(s),
	}}}
}

// markLast puts one cache block on the last message.
func markLast(msgs []any, s agent.ModelSettings) {
	if len(msgs) == 0 {
		return
	}

	last, ok := msgs[len(msgs)-1].(map[string]any)
	if !ok {
		return
	}

	switch c := last[modeladapter.KeyContent].(type) {
	case string:
		last[modeladapter.KeyContent] = []any{map[string]any{
			modeladapter.KeyType: modeladapter.KeyText, modeladapter.KeyText: c, keyCache: modeladapter.CacheControl(s),
		}}
	case []any:
		if len(c) > 0 {
			if blk, isMap := c[len(c)-1].(map[string]any); isMap {
				blk[keyCache] = modeladapter.CacheControl(s)
			}
		}
	default:
		last[keyCache] = modeladapter.CacheControl(s)
	}
}

func tools(specs []agent.ToolSpec, s agent.ModelSettings) []any {
	out := make([]any, 0, len(specs))

	for i := range specs {
		out = append(out, map[string]any{
			modeladapter.KeyType: keyFunc,
			keyFunc: map[string]any{
				"name":        string(specs[i].Name),
				"description": specs[i].Description,
				"parameters":  modeladapter.ToolParameters(specs[i]),
			},
		})
	}

	if modeladapter.Breakpoints(s) && len(out) > 0 {
		if last, ok := out[len(out)-1].(map[string]any); ok {
			last[keyCache] = modeladapter.CacheControl(s)
		}
	}

	return out
}

// messages maps one message of the port to messages of the format. A tool
// message with several results is one message for each result.
func (a *Adapter) messages(m agent.Message) []any {
	switch m.Role {
	case agent.RoleTool:
		out := make([]any, 0, len(m.Parts))

		for i := range m.Parts {
			if m.Parts[i].Kind != agent.PartToolResult {
				continue
			}

			r := m.Parts[i].Result
			out = append(out, map[string]any{
				modeladapter.KeyRole: "tool", keyToolID: r.CallID,
				modeladapter.KeyContent: string(modeladapter.Canonical(r.Content)),
			})
		}

		return out
	case agent.RoleAssistant:
		return []any{a.assistant(m)}
	case agent.RoleUser:
		return []any{
			map[string]any{modeladapter.KeyRole: "user", modeladapter.KeyContent: modeladapter.JoinText(m.Parts)},
		}
	default:
		return nil
	}
}

func (a *Adapter) assistant(m agent.Message) map[string]any {
	msg := map[string]any{modeladapter.KeyRole: "assistant"}

	if text := modeladapter.JoinText(m.Parts); text != "" {
		msg[modeladapter.KeyContent] = text
	} else {
		msg[modeladapter.KeyContent] = nil
	}

	var calls []any

	for i := range m.Parts {
		p := m.Parts[i]

		if p.Kind == agent.PartToolCall {
			calls = append(calls, map[string]any{
				"id": p.Call.ID, modeladapter.KeyType: keyFunc,
				keyFunc: map[string]any{
					"name": string(p.Call.Name), "arguments": string(modeladapter.Canonical(p.Call.Arguments)),
				},
			})
		}

		if p.Kind == agent.PartOpaque {
			if err := putOpaque(msg, p.Opaque); err != nil {
				a.ep.Log.Debug("model call: an opaque part was dropped", slog.String("reason", err.Error()))
			}
		}
	}

	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}

	return msg
}

// opaqueValue is the content of an opaque part of this format.
type opaqueValue struct {
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

// errDropped reports an opaque part that the adapter does not send back.
var errDropped = errors.New("the part is not for this format or is not valid")

// putOpaque puts the value of an opaque part back at its path, unchanged. A
// part of another format, a part that does not parse and a path that the
// adapter owns are dropped.
func putOpaque(msg map[string]any, o agent.OpaqueData) error {
	if o.Format != Format {
		return errDropped
	}

	var v opaqueValue
	if json.Unmarshal(o.Bytes, &v) != nil || v.Path == "" {
		return errDropped
	}

	// Defense in depth: the document refuses an owned path in reasoning.keep.
	// This check stays so that a part from an old document cannot write
	// over a field of the adapter.
	if ownedpath.ReasoningConflict(Format, []string{v.Path}) != nil {
		return errDropped
	}

	if err := ownedpath.Set(msg, v.Path, v.Value); err != nil {
		return fmt.Errorf("%w: %w", errDropped, err)
	}

	return nil
}

// response maps the answer to the port.
func (a *Adapter) response(ans answer) (agent.ModelResponse, error) {
	s := a.ep.Settings

	if rawString(ans.message["refusal"]) != "" {
		return agent.ModelResponse{}, fmt.Errorf("%w: the model refused", agent.ErrModelRefused)
	}

	var parts []agent.Part

	for _, entry := range s.ReasoningKeep {
		v, ok := modeladapter.Lookup(ans.message, entry)
		if !ok {
			continue
		}

		b, err := json.Marshal(opaqueValue{Path: entry, Value: v})
		if err != nil {
			return agent.ModelResponse{}, fmt.Errorf("%w: a reasoning part does not encode", agent.ErrModelUnavailable)
		}

		parts = append(parts, modeladapter.OpaquePart(Format, b))
	}

	if text := contentText(ans.message[modeladapter.KeyContent]); text != "" {
		parts = append(parts, modeladapter.TextPart(text))
	}

	calls, err := toolCalls(ans.message["tool_calls"])
	if err != nil {
		return agent.ModelResponse{}, err
	}

	parts = append(parts, calls...)

	stop, err := stopKind(ans.finishReason, len(calls))
	if err != nil {
		return agent.ModelResponse{}, err
	}

	if len(parts) == 0 && stop == agent.StopEnd {
		return agent.ModelResponse{}, fmt.Errorf("%w: the answer is empty", agent.ErrModelUnavailable)
	}

	model := ans.model
	if model == "" {
		model = s.Model
	}

	return modeladapter.Response(parts, stop, usageOf(ans), model), nil
}

func usageOf(ans answer) agent.Usage {
	u := agent.Usage{
		InputTokens: ans.usage.prompt, OutputTokens: ans.usage.completion,
		CacheReadTokens: 0, CacheWriteTokens: 0,
	}

	if ans.usage.cached > 0 {
		u.CacheReadTokens = min(ans.usage.cached, u.InputTokens)
		u.InputTokens -= u.CacheReadTokens
	}

	return u
}

// stopKind maps a finish reason. An unknown value fails closed.
func stopKind(reason string, calls int) (agent.StopKind, error) {
	switch reason {
	case "stop":
		if calls > 0 {
			return agent.StopToolUse, nil
		}

		return agent.StopEnd, nil
	case "tool_calls", "function_call":
		return agent.StopToolUse, nil
	case "length":
		return agent.StopMaxTokens, nil
	case "content_filter":
		return "", fmt.Errorf("%w: the content filter of the server ended the answer", agent.ErrModelRefused)
	default:
		return "", fmt.Errorf("%w: the server sent an unknown stop value", agent.ErrModelRequest)
	}
}

func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}

	return s
}

// textPart is a text part of a content that is a list.
type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// contentText reads a content that is a string or a list of text parts.
func contentText(raw json.RawMessage) string {
	if s := rawString(raw); s != "" {
		return s
	}

	var list []textPart
	if json.Unmarshal(raw, &list) != nil {
		return ""
	}

	var texts []string

	for _, p := range list {
		if p.Type == modeladapter.KeyText && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}

	return strings.Join(texts, "\n")
}

type wireCall struct {
	ID       string       `json:"id"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func toolCalls(raw json.RawMessage) ([]agent.Part, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}

	var list []wireCall
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%w: the tool calls do not parse", agent.ErrModelUnavailable)
	}

	parts := make([]agent.Part, 0, len(list))

	for _, c := range list {
		args := c.Function.Arguments
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}

		if c.ID == "" || c.Function.Name == "" || !json.Valid([]byte(args)) {
			return nil, fmt.Errorf("%w: a tool call is not valid", agent.ErrModelUnavailable)
		}

		parts = append(parts, modeladapter.ToolCallPart(c.ID, c.Function.Name, json.RawMessage(args)))
	}

	return parts, nil
}
