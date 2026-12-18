package chatcompletions

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
)

// The members of an answer are read by name from a modeladapter.Object. The
// names are the names of the format.

// answer is the whole answer of one call, from a whole body or from the
// stream.
type answer struct {
	model        string
	message      modeladapter.Object
	finishReason string
	usage        usage
}

type usage struct {
	prompt, completion, cached int64
}

func parseUsage(o modeladapter.Object) usage {
	return usage{
		prompt:     o.Int("prompt_tokens"),
		completion: o.Int("completion_tokens"),
		cached:     o.Object("prompt_tokens_details").Int("cached_tokens"),
	}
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

	choices := w.List("choices")

	if w.Has("error") && len(choices) == 0 {
		return answer{}, a.eventError(data)
	}

	if len(choices) == 0 {
		return answer{}, fmt.Errorf("%w: the answer has no choice", agent.ErrModelUnavailable)
	}

	choice := modeladapter.ParseObject(choices[0])

	message := choice.Object("message")
	if message == nil {
		return answer{}, fmt.Errorf("%w: the answer has no message", agent.ErrModelUnavailable)
	}

	return answer{
		model: w.String("model"), message: message,
		finishReason: choice.String("finish_reason"), usage: parseUsage(w.Object("usage")),
	}, nil
}

func (a *Adapter) eventError(data []byte) error {
	return modeladapter.MapError(modeladapter.StatusEvent, nil, data, a.ep.Settings, a.ep.Clock())
}

// readStream reads the server-sent events to the end and builds one answer.
// It ignores comment lines, and an error event with the status 200 is an
// error of the call.
func (a *Adapter) readStream(ctx context.Context, body io.ReadCloser) (answer, error) {
	defer modeladapter.Discard(body)

	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, modeladapter.StreamScanBytes), modeladapter.MaxBodyBytes)

	ans := answer{model: "", message: nil, finishReason: "", usage: usage{prompt: 0, completion: 0, cached: 0}}
	built := map[string]any{}
	done := false

	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok { // A comment, an event name or a blank line.
			continue
		}

		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			done = true

			break
		}

		if err := a.applyChunk([]byte(data), &ans, built); err != nil {
			return answer{}, err
		}
	}

	if err := sc.Err(); err != nil {
		return answer{}, modeladapter.ReadError(ctx, err)
	}

	if !done && ans.finishReason == "" {
		return answer{}, fmt.Errorf("%w: the stream ended early", agent.ErrModelUnavailable)
	}

	raw, err := json.Marshal(modeladapter.Freeze(built))
	if err != nil {
		return answer{}, fmt.Errorf("%w: the stream does not encode", agent.ErrModelUnavailable)
	}

	ans.message = modeladapter.ParseObject(raw)

	return ans, nil
}

func (a *Adapter) applyChunk(data []byte, ans *answer, built map[string]any) error {
	c := modeladapter.ParseObject(data)
	if c == nil {
		return fmt.Errorf("%w: a stream event does not parse", agent.ErrModelUnavailable)
	}

	if c.Has("error") {
		return a.eventError(data)
	}

	if m := c.String("model"); m != "" {
		ans.model = m
	}

	if c.Has("usage") {
		ans.usage = parseUsage(c.Object("usage"))
	}

	choices := c.List("choices")
	if len(choices) == 0 {
		return nil
	}

	choice := modeladapter.ParseObject(choices[0])

	if fr := choice.String("finish_reason"); fr != "" {
		ans.finishReason = fr
	}

	delta, ok := modeladapter.DecodeNumbers(choice["delta"])
	if !ok && choice.Has("delta") {
		return fmt.Errorf("%w: a stream delta does not parse", agent.ErrModelUnavailable)
	}

	for k, v := range delta {
		built[k] = modeladapter.MergeDelta(built[k], v)
	}

	return nil
}
