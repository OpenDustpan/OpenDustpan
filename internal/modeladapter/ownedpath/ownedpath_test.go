package ownedpath_test

import (
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/internal/modeladapter/ownedpath"
)

func obj(kv ...any) map[string]any {
	m := map[string]any{}

	for i := 0; i+1 < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			continue
		}

		m[key] = kv[i+1]
	}

	return m
}

func TestProviderFields_OwnedPath_Table(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		fields  map[string]any
		wantErr bool
	}{
		{"free key", obj("num_ctx", 8192), false},
		{"free nested", obj("reasoning", obj("effort", "high")), false},
		{"model", obj("model", "x"), true},
		{"messages", obj("messages", []any{}), true},
		{"system", obj("system", "x"), true},
		{"input", obj("input", "x"), true},
		{"tools", obj("tools", []any{}), true},
		{"tool_choice", obj("tool_choice", "auto"), true},
		{"parallel_tool_calls", obj("parallel_tool_calls", true), true},
		{"stream", obj("stream", true), true},
		{"stream_options", obj("stream_options", obj("include_usage", true)), true},
		{"below stream_options", obj("stream_options", obj("x", 1)), true},
		{"output field", obj("max_tokens", 5), true},
		{"body field", obj("metadata", obj("session", "x")), true},
		{"below body field", obj("metadata", obj("session", obj("x", 1))), true},
		{"sibling of body field", obj("metadata", obj("tag", "x")), false},
		{"value above an owned path is not an object", obj("metadata", "x"), true},
		{"user", obj("user", "x"), true},
		{"safety_identifier", obj("safety_identifier", "x"), true},
		{"metadata.user_id", obj("metadata", obj("user_id", "x")), true},
		{"cache_control top", obj("cache_control", obj("type", "ephemeral")), true},
		{"cache_control deep", obj("a", obj("b", obj("cache_control", 1))), true},
		{"too deep", obj("a", obj("b", obj("c", obj("d", obj("e", obj("f", obj("g", obj("h", obj("i", 1))))))))), true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			err := ownedpath.Conflict("max_tokens", "metadata.session", c.fields)
			if (err != nil) != c.wantErr || (err != nil && !errors.Is(err, ownedpath.ErrConflict)) {
				t.Fatalf("Conflict() = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

func TestReasoningConflict(t *testing.T) {
	t.Parallel()

	for _, e := range []string{"content", "tool_calls", "role", "content.x"} {
		if ownedpath.ReasoningConflict("chat-completions", []string{e}) == nil {
			t.Fatalf("entry %q passed", e)
		}
	}

	for _, e := range []string{"reasoning_details", "message.reasoning"} {
		if err := ownedpath.ReasoningConflict("chat-completions", []string{e}); err != nil {
			t.Fatalf("entry %q = %v", e, err)
		}
	}

	if ownedpath.ReasoningConflict(ownedpath.FormatMessages, []string{"tool_use"}) == nil ||
		ownedpath.ReasoningConflict(ownedpath.FormatMessages, []string{"thinking"}) != nil {
		t.Fatal("messages entries: tool_use must fail and thinking must pass")
	}
}

func TestHeaderConflict(t *testing.T) {
	t.Parallel()

	if ownedpath.HeaderConflict("X-User-Email") == nil || ownedpath.HeaderConflict("x-session-id") != nil {
		t.Fatal("an end-user header must fail and a session header must pass")
	}
}

func TestMerge_NeverOverwritesOwned(t *testing.T) {
	t.Parallel()

	body := obj("model", "adapter", "metadata", obj("session", "key"), "max_tokens", 5)
	extra := obj("model", "evil", "metadata", obj("session", "evil", "tag", "ok"), "max_tokens", obj("x", 1), "n", 1)

	ownedpath.Merge(body, extra)

	want := obj("model", "adapter", "metadata", obj("session", "key", "tag", "ok"), "max_tokens", 5, "n", 1)
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("body = %v, want %v", body, want)
	}
}

func TestSet(t *testing.T) {
	t.Parallel()

	body := obj("a", "x")
	err := ownedpath.Set(body, "b.c.d", 1)
	if err != nil || !reflect.DeepEqual(body, obj("a", "x", "b", obj("c", obj("d", 1)))) {
		t.Fatalf("Set() = %v body %v", err, body)
	}

	if ownedpath.Set(body, "a.b", 1) == nil {
		t.Fatal("Set() through a value that is not an object passed")
	}
}
