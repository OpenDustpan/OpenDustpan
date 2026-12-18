package messages

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/modeladapter"
)

// The names of the members below are the names of the format.

func noUsage() usage {
	return usage{InputTokens: 0, OutputTokens: 0, CacheReadTokens: 0, CacheWriteTokens: 0}
}

type usage struct {
	InputTokens      int64 `json:"input_tokens"`                //nolint:tagliatelle // The name in the format.
	OutputTokens     int64 `json:"output_tokens"`               //nolint:tagliatelle // The name in the format.
	CacheReadTokens  int64 `json:"cache_read_input_tokens"`     //nolint:tagliatelle // The name in the format.
	CacheWriteTokens int64 `json:"cache_creation_input_tokens"` //nolint:tagliatelle // The name in the format.
}

type answer struct {
	model      string
	blocks     []json.RawMessage
	stopReason string
	usage      usage
}

type wireAnswer struct {
	Type       string            `json:"type"`
	Model      string            `json:"model"`
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"` //nolint:tagliatelle // The name in the format.
	Usage      usage             `json:"usage"`
	Error      json.RawMessage   `json:"error"`
}

func (a *Adapter) eventError(data []byte) error {
	return modeladapter.MapError(modeladapter.StatusEvent, nil, data, a.ep.Settings, a.ep.Clock())
}

func (a *Adapter) readWhole(ctx context.Context, body io.ReadCloser) (answer, error) {
	data, err := modeladapter.ReadAll(ctx, body)
	if err != nil {
		return answer{}, err
	}

	var w wireAnswer
	if err := json.Unmarshal(data, &w); err != nil {
		return answer{}, fmt.Errorf("%w: the answer does not parse", agent.ErrModelUnavailable)
	}

	if w.Type == "error" || (len(w.Error) > 0 && len(w.Content) == 0) {
		return answer{}, a.eventError(data)
	}

	return answer{model: w.Model, blocks: w.Content, stopReason: w.StopReason, usage: w.Usage}, nil
}

type streamMessage struct {
	Model string `json:"model"`
	Usage usage  `json:"usage"`
}

// streamEvent holds the members of the events that the adapter reads.
type streamEvent struct {
	Type         string          `json:"type"`
	Index        int             `json:"index"`
	Error        json.RawMessage `json:"error"`
	Message      streamMessage   `json:"message"`
	ContentBlock map[string]any  `json:"content_block"` //nolint:tagliatelle // The name in the format.
	Delta        map[string]any  `json:"delta"`
	Usage        usage           `json:"usage"`
}

// streamState is what the reader of a stream has built so far.
type streamState struct {
	ans     answer
	blocks  map[int]map[string]any
	partial map[int]*strings.Builder
	stopped bool
}

// readStream reads the server-sent events to the end and builds one answer.
// It ignores comment lines, and an error event with the status 200 is an
// error of the call.
func (a *Adapter) readStream(ctx context.Context, body io.ReadCloser) (answer, error) {
	defer modeladapter.Discard(body)

	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, modeladapter.StreamScanBytes), modeladapter.MaxBodyBytes)

	st := &streamState{
		ans:     answer{model: "", blocks: nil, stopReason: "", usage: noUsage()},
		blocks:  map[int]map[string]any{},
		partial: map[int]*strings.Builder{},
		stopped: false,
	}

	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}

		if err := a.applyEvent([]byte(strings.TrimSpace(data)), st); err != nil {
			return answer{}, err
		}
	}

	if err := sc.Err(); err != nil {
		return answer{}, modeladapter.ReadError(ctx, err)
	}

	if !st.stopped && st.ans.stopReason == "" {
		return answer{}, fmt.Errorf("%w: the stream ended early", agent.ErrModelUnavailable)
	}

	if err := st.finish(); err != nil {
		return answer{}, err
	}

	return st.ans, nil
}

func (a *Adapter) applyEvent(data []byte, st *streamState) error {
	var ev streamEvent

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	if err := dec.Decode(&ev); err != nil {
		return fmt.Errorf("%w: a stream event does not parse", agent.ErrModelUnavailable)
	}

	switch ev.Type {
	case "error":
		return a.eventError(data)
	case "message_start":
		st.ans.model = ev.Message.Model
		st.ans.usage = ev.Message.Usage
	case "content_block_start":
		st.blocks[ev.Index] = ev.ContentBlock
	case "content_block_delta":
		applyDelta(st, ev)
	case "message_delta":
		if sr, ok := ev.Delta["stop_reason"].(string); ok {
			st.ans.stopReason = sr
		}

		mergeUsage(&st.ans.usage, ev.Usage)
	case "message_stop":
		st.stopped = true
	default:
	}

	return nil
}

// finish writes the blocks in the order of their index, with the input of
// each tool call that the partial JSON built.
func (st *streamState) finish() error {
	indexes := make([]int, 0, len(st.blocks))
	for i := range st.blocks {
		indexes = append(indexes, i)
	}

	slices.Sort(indexes)

	for _, i := range indexes {
		blk := st.blocks[i]
		if blk == nil {
			return fmt.Errorf("%w: a block has no start event", agent.ErrModelUnavailable)
		}

		if b, ok := st.partial[i]; ok && b.Len() > 0 {
			blk["input"] = json.RawMessage(b.String())
		}

		raw, err := json.Marshal(blk)
		if err != nil {
			return fmt.Errorf("%w: a block does not encode", agent.ErrModelUnavailable)
		}

		st.ans.blocks = append(st.ans.blocks, raw)
	}

	return nil
}

func mergeUsage(dst *usage, src usage) {
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}

	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}

	if src.CacheReadTokens > 0 {
		dst.CacheReadTokens = src.CacheReadTokens
	}

	if src.CacheWriteTokens > 0 {
		dst.CacheWriteTokens = src.CacheWriteTokens
	}
}

// applyDelta appends each string field of the delta, other than type, to the
// field of the block with the same name. The partial JSON of a tool call
// builds the input of the block.
func applyDelta(st *streamState, ev streamEvent) {
	blk, ok := st.blocks[ev.Index]
	if !ok {
		return
	}

	for k, v := range ev.Delta {
		text, isString := v.(string)
		if !isString || k == modeladapter.KeyType {
			continue
		}

		if k == "partial_json" {
			if st.partial[ev.Index] == nil {
				st.partial[ev.Index] = &strings.Builder{}
			}

			st.partial[ev.Index].WriteString(text) //nolint:gosec // A strings.Builder never fails.

			continue
		}

		prev, isText := blk[k].(string)
		if !isText {
			prev = ""
		}

		blk[k] = prev + text
	}
}
