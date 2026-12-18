package chatcompletions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/modeladapter"
)

// answer is the whole answer of one call, from a whole body or from the
// stream.
type answer struct {
	model        string
	message      map[string]json.RawMessage
	finishReason string
	usage        usage
}

// The names of the members below are the names of the format.

func noUsage() usage { return usage{PromptTokens: 0, CompletionTokens: 0, PromptTokensDetails: nil} }

type usage struct {
	PromptTokens        int64         `json:"prompt_tokens"`         //nolint:tagliatelle // The name in the format.
	CompletionTokens    int64         `json:"completion_tokens"`     //nolint:tagliatelle // The name in the format.
	PromptTokensDetails *promptDetail `json:"prompt_tokens_details"` //nolint:tagliatelle // The name in the format.
}

type promptDetail struct {
	CachedTokens int64 `json:"cached_tokens"` //nolint:tagliatelle // The name in the format.
}

type wireChoice struct {
	Message      map[string]json.RawMessage `json:"message"`
	FinishReason *string                    `json:"finish_reason"` //nolint:tagliatelle // The name in the format.
}

type wireAnswer struct {
	Model   string          `json:"model"`
	Choices []wireChoice    `json:"choices"`
	Usage   *usage          `json:"usage"`
	Error   json.RawMessage `json:"error"`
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

	if len(w.Error) > 0 && len(w.Choices) == 0 {
		return answer{}, a.eventError(data)
	}

	if len(w.Choices) == 0 || w.Choices[0].Message == nil {
		return answer{}, fmt.Errorf("%w: the answer has no choice", agent.ErrModelUnavailable)
	}

	ans := answer{model: w.Model, message: w.Choices[0].Message, finishReason: "", usage: noUsage()}
	if w.Choices[0].FinishReason != nil {
		ans.finishReason = *w.Choices[0].FinishReason
	}

	if w.Usage != nil {
		ans.usage = *w.Usage
	}

	return ans, nil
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

	ans := answer{model: "", message: nil, finishReason: "", usage: noUsage()}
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

	raw, err := json.Marshal(built)
	if err != nil {
		return answer{}, fmt.Errorf("%w: the stream does not encode", agent.ErrModelUnavailable)
	}

	if err := json.Unmarshal(raw, &ans.message); err != nil {
		return answer{}, fmt.Errorf("%w: the stream does not decode", agent.ErrModelUnavailable)
	}

	return ans, nil
}

type wireChunk struct {
	Model   string          `json:"model"`
	Error   json.RawMessage `json:"error"`
	Usage   *usage          `json:"usage"`
	Choices []chunkChoice   `json:"choices"`
}

type chunkChoice struct {
	Delta        map[string]any `json:"delta"`
	FinishReason *string        `json:"finish_reason"` //nolint:tagliatelle // The name in the format.
}

func (a *Adapter) applyChunk(data []byte, ans *answer, built map[string]any) error {
	var c wireChunk

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	if err := dec.Decode(&c); err != nil {
		return fmt.Errorf("%w: a stream event does not parse", agent.ErrModelUnavailable)
	}

	if len(c.Error) > 0 {
		return a.eventError(data)
	}

	if c.Model != "" {
		ans.model = c.Model
	}

	if c.Usage != nil {
		ans.usage = *c.Usage
	}

	if len(c.Choices) == 0 {
		return nil
	}

	if c.Choices[0].FinishReason != nil {
		ans.finishReason = *c.Choices[0].FinishReason
	}

	for k, v := range c.Choices[0].Delta {
		built[k] = modeladapter.MergeDelta(built[k], v)
	}

	return nil
}
