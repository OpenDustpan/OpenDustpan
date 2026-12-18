package modeladapter

import (
	"encoding/json"
	"io"

	"opendustpan.org/opendustpan/internal/agent"
)

// TextPart returns a text part.
func TextPart(text string) agent.Part {
	return agent.Part{
		Kind: agent.PartText, Text: text,
		Call: agent.ToolCall{ID: "", Name: "", Arguments: nil}, Result: noResult(), Opaque: noOpaque(),
	}
}

// ToolCallPart returns a tool call part.
func ToolCallPart(id, name string, args json.RawMessage) agent.Part {
	return agent.Part{
		Kind: agent.PartToolCall,
		Text: "",
		Call: agent.ToolCall{
			ID:        id,
			Name:      agent.ToolName(name),
			Arguments: args,
		},
		Result: noResult(),
		Opaque: noOpaque(),
	}
}

// OpaquePart returns an opaque part of the format.
func OpaquePart(format string, data []byte) agent.Part {
	return agent.Part{
		Kind: agent.PartOpaque, Text: "",
		Call: agent.ToolCall{ID: "", Name: "", Arguments: nil}, Result: noResult(),
		Opaque: agent.OpaqueData{Format: format, Bytes: data},
	}
}

// Response returns the answer of a call with no request ID. The caller sets
// RequestID.
func Response(parts []agent.Part, stop agent.StopKind, usage agent.Usage, model string) agent.ModelResponse {
	return agent.ModelResponse{
		Message: agent.Message{Role: agent.RoleAssistant, Parts: parts},
		Stop:    stop, Usage: usage, Model: model, RequestID: "",
	}
}

func noResult() agent.ToolResult { return agent.ToolResult{CallID: "", Content: nil, IsError: false} }

func noOpaque() agent.OpaqueData { return agent.OpaqueData{Format: "", Bytes: nil} }

// Discard closes c. The result of the close of a body that the caller read
// does not change the result of the call, so a failure is dropped.
func Discard(c io.Closer) {
	if err := c.Close(); err != nil {
		return // Nothing to undo: the call has its result.
	}
}

// Breakpoints reports whether the cache mode of the connection is
// breakpoints.
func Breakpoints(s agent.ModelSettings) bool { return s.CacheMode == "breakpoints" }

// StreamScanBytes is the initial buffer of the line scanner of a stream.
const StreamScanBytes = 64 << 10
