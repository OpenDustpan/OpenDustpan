// Package messages is the adapter of the model port for servers that speak
// the messages format. One adapter serves every server of the format: a
// difference between servers is a field of the connection document, and no
// code path names a provider or a host.
package messages

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
	"opendustpan.org/opendustpan/internal/modeladapter/ownedpath"
)

// Format is the name of the format in a connection document.
const Format = "messages"

const (
	path      = "/messages"
	transport = "stream"
	keyCache  = "cache_control"
	keyTool   = "tool_use"
)

// Adapter implements agent.Model for the messages format.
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

func (a *Adapter) body(req agent.ModelRequest) ([]byte, error) {
	s := a.ep.Settings

	msgs := make([]any, 0, len(req.Messages))
	for i := range req.Messages {
		msgs = append(msgs, message(req.Messages[i]))
	}

	if modeladapter.Breakpoints(s) {
		markLast(msgs, s)
	}

	body := map[string]any{"model": s.Model, "messages": msgs}
	body[s.OutputField] = modeladapter.OutputLimit(req, s)

	addSystem(body, req.System, s)
	addToolFields(body, req, s)

	if s.Transport == transport {
		body[modeladapter.KeyStream] = true
	}

	if key := a.ep.ConversationKey(req.Conversation); key != "" && s.KeyBodyField != "" {
		if err := ownedpath.Set(body, s.KeyBodyField, key); err != nil {
			return nil, fmt.Errorf("%w: the conversation key field is not valid", agent.ErrModelRequest)
		}
	}

	ownedpath.Merge(body, s.ProviderFields)

	out, err := modeladapter.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w: the request does not encode", agent.ErrModelRequest)
	}

	return out, nil
}

func addSystem(body map[string]any, system string, s agent.ModelSettings) {
	switch {
	case system == "":
	case modeladapter.Breakpoints(s):
		body["system"] = []any{
			map[string]any{
				modeladapter.KeyType: modeladapter.KeyText,
				modeladapter.KeyText: system,
				keyCache:             modeladapter.CacheControl(s),
			},
		}
	default:
		body["system"] = system
	}
}

func addToolFields(body map[string]any, req agent.ModelRequest, s agent.ModelSettings) {
	if len(req.Tools) == 0 {
		return
	}

	body["tools"] = tools(req.Tools, s)

	if s.ToolChoice != "auto" {
		return
	}

	choice := map[string]any{modeladapter.KeyType: "auto"}

	switch s.ToolParallel {
	case "on":
		choice["disable_parallel_tool_use"] = false
	case "off":
		choice["disable_parallel_tool_use"] = true
	default:
	}

	body["tool_choice"] = choice
}

func tools(specs []agent.ToolSpec, s agent.ModelSettings) []any {
	out := make([]any, 0, len(specs))

	for i := range specs {
		out = append(out, map[string]any{
			"name":         string(specs[i].Name),
			"description":  specs[i].Description,
			"input_schema": modeladapter.ToolParameters(specs[i]),
		})
	}

	if modeladapter.Breakpoints(s) && len(out) > 0 {
		if last, ok := out[len(out)-1].(map[string]any); ok {
			last[keyCache] = modeladapter.CacheControl(s)
		}
	}

	return out
}

// markLast puts one cache block on the last block of the last message.
func markLast(msgs []any, s agent.ModelSettings) {
	if len(msgs) == 0 {
		return
	}

	last, ok := msgs[len(msgs)-1].(map[string]any)
	if !ok {
		return
	}

	blocks, ok := last[modeladapter.KeyContent].([]any)
	if !ok || len(blocks) == 0 {
		return
	}

	// An opaque block goes back unchanged, so the mark goes on a block that
	// the adapter wrote.
	if blk, isMap := blocks[len(blocks)-1].(map[string]any); isMap {
		blk[keyCache] = modeladapter.CacheControl(s)
	}
}

func message(m agent.Message) map[string]any {
	if m.Role == agent.RoleAssistant {
		return map[string]any{modeladapter.KeyRole: "assistant", modeladapter.KeyContent: assistantBlocks(m)}
	}

	if m.Role == agent.RoleTool {
		return map[string]any{modeladapter.KeyRole: "user", modeladapter.KeyContent: toolResults(m)}
	}

	return userMessage(m)
}

func toolResults(m agent.Message) []any {
	blocks := make([]any, 0, len(m.Parts))

	for i := range m.Parts {
		if m.Parts[i].Kind != agent.PartToolResult {
			continue
		}

		r := m.Parts[i].Result
		blk := map[string]any{
			modeladapter.KeyType: "tool_result", "tool_use_id": r.CallID,
			modeladapter.KeyContent: string(modeladapter.Canonical(r.Content)),
		}

		if r.IsError {
			blk["is_error"] = true
		}

		blocks = append(blocks, blk)
	}

	return blocks
}

func userMessage(m agent.Message) map[string]any {
	return map[string]any{modeladapter.KeyRole: "user", modeladapter.KeyContent: []any{
		map[string]any{
			modeladapter.KeyType: modeladapter.KeyText,
			modeladapter.KeyText: modeladapter.JoinText(m.Parts),
		},
	}}
}

func assistantBlocks(m agent.Message) []any {
	var blocks []any

	// Opaque blocks first, as the server sent them.
	for i := range m.Parts {
		p := m.Parts[i]
		if p.Kind == agent.PartOpaque && p.Opaque.Format == Format && json.Valid(p.Opaque.Bytes) {
			blocks = append(blocks, json.RawMessage(p.Opaque.Bytes))
		}
	}

	if text := modeladapter.JoinText(m.Parts); text != "" {
		blocks = append(blocks, map[string]any{modeladapter.KeyType: modeladapter.KeyText, modeladapter.KeyText: text})
	}

	for i := range m.Parts {
		if m.Parts[i].Kind != agent.PartToolCall {
			continue
		}

		c := m.Parts[i].Call
		blocks = append(blocks, map[string]any{
			modeladapter.KeyType: keyTool,
			"id":                 c.ID,
			"name":               string(c.Name),
			"input":              modeladapter.Canonical(c.Arguments),
		})
	}

	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{modeladapter.KeyType: modeladapter.KeyText, modeladapter.KeyText: ""})
	}

	return blocks
}

// blockHead is the part of a content block that the adapter reads.
type blockHead struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func (a *Adapter) response(ans answer) (agent.ModelResponse, error) {
	s := a.ep.Settings

	var parts []agent.Part

	calls := 0

	for _, raw := range ans.blocks {
		var head blockHead
		if err := json.Unmarshal(raw, &head); err != nil {
			return agent.ModelResponse{}, fmt.Errorf("%w: a block does not parse", agent.ErrModelUnavailable)
		}

		part, isCall, err := blockPart(head, raw, s.ReasoningKeep)
		if err != nil {
			return agent.ModelResponse{}, err
		}

		if part != nil {
			parts = append(parts, *part)
		}

		if isCall {
			calls++
		}
	}

	stop, err := stopKind(ans.stopReason, calls)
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

	usage := agent.Usage{
		InputTokens: ans.usage.input, OutputTokens: ans.usage.output,
		CacheReadTokens: ans.usage.cacheRead, CacheWriteTokens: ans.usage.cacheWrite,
	}

	return modeladapter.Response(parts, stop, usage, model), nil
}

// blockPart maps one content block to a part. It returns nil for a block that
// the adapter does not keep, and true for a tool call.
func blockPart(head blockHead, raw json.RawMessage, keep []string) (*agent.Part, bool, error) {
	switch {
	case slices.Contains(keep, head.Type):
		part := modeladapter.OpaquePart(Format, slices.Clone(raw))

		return &part, false, nil
	case head.Type == modeladapter.KeyText && head.Text != "":
		part := modeladapter.TextPart(head.Text)

		return &part, false, nil
	case head.Type == keyTool:
		input := head.Input
		if len(input) == 0 || string(input) == "null" {
			input = json.RawMessage("{}")
		}

		if head.ID == "" || head.Name == "" || !json.Valid(input) {
			return nil, false, fmt.Errorf("%w: a tool call is not valid", agent.ErrModelUnavailable)
		}

		part := modeladapter.ToolCallPart(head.ID, head.Name, input)

		return &part, true, nil
	default:
		return nil, false, nil
	}
}

// stopKind maps a stop reason. An unknown value fails closed.
func stopKind(reason string, calls int) (agent.StopKind, error) {
	switch reason {
	case "end_turn", "stop_sequence":
		if calls > 0 {
			return agent.StopToolUse, nil
		}

		return agent.StopEnd, nil
	case keyTool:
		return agent.StopToolUse, nil
	case "max_tokens":
		return agent.StopMaxTokens, nil
	case "refusal":
		return "", fmt.Errorf("%w: the model refused", agent.ErrModelRefused)
	default:
		return "", fmt.Errorf("%w: the server sent an unknown stop value", agent.ErrModelRequest)
	}
}
