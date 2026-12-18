package messages

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
)

// The members of an answer are read by name from a modeladapter.Object. The
// names are the names of the format.

type usage struct {
	input, output, cacheRead, cacheWrite int64
}

func parseUsage(o modeladapter.Object) usage {
	return usage{
		input: o.Int("input_tokens"), output: o.Int("output_tokens"),
		cacheRead: o.Int("cache_read_input_tokens"), cacheWrite: o.Int("cache_creation_input_tokens"),
	}
}

type answer struct {
	model      string
	blocks     []json.RawMessage
	stopReason string
	usage      usage
}

func (a *Adapter) eventError(data []byte) error {
	return modeladapter.MapError(modeladapter.StatusEvent, nil, data, a.ep.Settings, a.ep.Clock())
}

func (a *Adapter) readWhole(ctx context.Context, body io.ReadCloser) (answer, error) {
	data, err := modeladapter.ReadAll(ctx, body)
	if err != nil {
		return answer{}, err
	}

	w := modeladapter.ParseObject(data)
	if w == nil {
		return answer{}, fmt.Errorf("%w: the answer does not parse", agent.ErrModelUnavailable)
	}

	blocks := w.List("content")

	if w.String("type") == "error" || (w.Has("error") && len(blocks) == 0) {
		return answer{}, a.eventError(data)
	}

	return answer{
		model: w.String("model"), blocks: blocks, stopReason: w.String("stop_reason"),
		usage: parseUsage(w.Object("usage")),
	}, nil
}

// streamState is what the reader of a stream has built so far.
type streamState struct {
	ans     answer
	blocks  map[int]map[string]any
	partial map[int][]string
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
		ans: answer{
			model:      "",
			blocks:     nil,
			stopReason: "",
			usage:      usage{input: 0, output: 0, cacheRead: 0, cacheWrite: 0},
		},
		blocks:  map[int]map[string]any{},
		partial: map[int][]string{},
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
	ev := modeladapter.ParseObject(data)
	if ev == nil {
		return fmt.Errorf("%w: a stream event does not parse", agent.ErrModelUnavailable)
	}

	index := int(ev.Int("index"))

	switch ev.String("type") {
	case "error":
		return a.eventError(data)
	case "message_start":
		msg := ev.Object("message")
		st.ans.model = msg.String("model")
		st.ans.usage = parseUsage(msg.Object("usage"))
	case "content_block_start":
		blk, ok := modeladapter.DecodeNumbers(ev["content_block"])
		if !ok {
			return fmt.Errorf("%w: a block does not parse", agent.ErrModelUnavailable)
		}

		st.blocks[index] = blk
	case "content_block_delta":
		delta, _ := modeladapter.DecodeNumbers(ev["delta"])
		applyDelta(st, index, delta)
	case "message_delta":
		if sr := ev.Object("delta").String("stop_reason"); sr != "" {
			st.ans.stopReason = sr
		}

		mergeUsage(&st.ans.usage, parseUsage(ev.Object("usage")))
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

		if joined := strings.Join(st.partial[i], ""); joined != "" {
			blk["input"] = json.RawMessage(joined)
		}

		raw, err := json.Marshal(modeladapter.Freeze(blk))
		if err != nil {
			return fmt.Errorf("%w: a block does not encode", agent.ErrModelUnavailable)
		}

		st.ans.blocks = append(st.ans.blocks, raw)
	}

	return nil
}

func mergeUsage(dst *usage, src usage) {
	if src.input > 0 {
		dst.input = src.input
	}

	if src.output > 0 {
		dst.output = src.output
	}

	if src.cacheRead > 0 {
		dst.cacheRead = src.cacheRead
	}

	if src.cacheWrite > 0 {
		dst.cacheWrite = src.cacheWrite
	}
}

// applyDelta appends each string field of the delta, other than type, to the
// field of the block with the same name. The partial JSON of a tool call
// builds the input of the block.
func applyDelta(st *streamState, index int, delta map[string]any) {
	blk := st.blocks[index]
	if blk == nil {
		return
	}

	for k, v := range delta {
		text, isString := v.(string)
		if !isString || k == modeladapter.KeyType {
			continue
		}

		if k == "partial_json" {
			st.partial[index] = append(st.partial[index], text)

			continue
		}

		out, ok := modeladapter.AppendText(blk[k], text)
		if !ok {
			out, _ = modeladapter.AppendText("", text)
		}

		blk[k] = out
	}
}
