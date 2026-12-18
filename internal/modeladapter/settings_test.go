package modeladapter_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/modeladapter"
	"opendustpan.org/opendustpan/internal/modeladapter/adaptertest"
	"opendustpan.org/opendustpan/internal/modeladapter/ownedpath"
)

// validEndpoint returns an endpoint that CheckEndpoint accepts.
func validEndpoint(t *testing.T) *modeladapter.Endpoint {
	t.Helper()

	return adaptertest.Endpoint(t, adaptertest.Document("chat-completions", "http://127.0.0.1:1/v1"))
}

func fields(m map[string]any) func(*modeladapter.Endpoint) {
	return func(e *modeladapter.Endpoint) { e.Settings.ProviderFields = m }
}

// TestCheckEndpoint_Hostile sends settings that the parser refuses straight
// to the check of the adapter, as if the parser had not run.
func TestCheckEndpoint_Hostile(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*modeladapter.Endpoint){
		"end-user field":    fields(map[string]any{"user": "a@example.com"}),
		"safety identifier": fields(map[string]any{"safety_identifier": "a"}),
		"metadata user":     fields(map[string]any{"metadata": map[string]any{"user_id": "a"}}),
		"owned model":       fields(map[string]any{"model": "other"}),
		"cache control":     fields(map[string]any{"a": map[string]any{"cache_control": 1}}),
		"owned output field": func(e *modeladapter.Endpoint) {
			e.Settings.ProviderFields = map[string]any{e.Settings.OutputField: 1}
		},
		"owned reasoning entry": func(e *modeladapter.Endpoint) { e.Settings.ReasoningKeep = []string{"tool_calls"} },
		"end-user header": func(e *modeladapter.Endpoint) {
			e.Settings.Headers = []agent.SettingEntry{{Name: "X-User-Email", Value: "a@example.com", Secret: ""}}
		},
		"end-user key header": func(e *modeladapter.Endpoint) { e.Settings.KeyHeaders = []string{"x-user-id"} },
		"no client":           func(e *modeladapter.Endpoint) { e.Client = nil },
		"no secret reader":    func(e *modeladapter.Endpoint) { e.Open = nil },
		"no clock":            func(e *modeladapter.Endpoint) { e.Clock = nil },
	}

	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ep := validEndpoint(t)
			edit(ep)

			if err := modeladapter.CheckEndpoint(ep); !errors.Is(err, agent.ErrInvalid) {
				t.Fatalf("CheckEndpoint() = %v, want ErrInvalid", err)
			}
		})
	}

	if err := modeladapter.CheckEndpoint(nil); !errors.Is(err, agent.ErrInvalid) {
		t.Fatalf("CheckEndpoint(nil) = %v, want ErrInvalid", err)
	}

	if err := modeladapter.CheckEndpoint(validEndpoint(t)); err != nil {
		t.Fatalf("CheckEndpoint(valid) = %v", err)
	}

	if err := modeladapter.CheckSettings(agentSettings(t)); err != nil {
		t.Fatalf("CheckSettings(valid) = %v", err)
	}

	ep := validEndpoint(t)
	ep.Settings.ProviderFields = map[string]any{"user": "a"}

	if err := modeladapter.CheckSettings(ep.Settings); !errors.Is(err, ownedpath.ErrConflict) {
		t.Fatalf("CheckSettings() = %v, want ErrConflict", err)
	}
}

func agentSettings(t *testing.T) agent.ModelSettings {
	t.Helper()

	return validEndpoint(t).Settings
}

// TestMergeDelta_LinearAppend: each text delta of a stream appends in place
// to the value that was built, so a server that sends 4 MiB in tiny deltas
// cannot make the reader copy the whole text for each delta.
func TestMergeDelta_LinearAppend(t *testing.T) {
	t.Parallel()

	const deltas = 4000

	piece := strings.Repeat("a", 64)
	first := modeladapter.MergeDelta(nil, piece)
	built := modeladapter.MergeDelta(first, piece)

	for range deltas - 2 {
		next := modeladapter.MergeDelta(built, piece)
		if next != built {
			t.Fatal("a text delta made a new value: each append copies the whole text")
		}
	}

	got, ok := modeladapter.Freeze(map[string]any{"text": built}).(map[string]any)["text"].(string)
	if !ok || got != strings.Repeat(piece, deltas) {
		t.Fatalf("the built text has %d bytes, want %d", len(got), deltas*len(piece))
	}

	// The same for a block of the messages format, through AppendText.
	blk, ok := modeladapter.AppendText("x", "y")
	if !ok {
		t.Fatal("AppendText() refused a string")
	}

	if again, _ := modeladapter.AppendText(blk, "z"); again != blk || modeladapter.Freeze(again) != "xyz" {
		t.Fatalf("AppendText() = %v, want the same buffer with xyz", modeladapter.Freeze(again))
	}

	if _, ok := modeladapter.AppendText(7, "z"); ok {
		t.Fatal("AppendText() accepted a number")
	}
}
