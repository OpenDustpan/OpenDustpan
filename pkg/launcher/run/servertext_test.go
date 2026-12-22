package run_test

import (
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestServerTextStaysOut checks each call of a phase against a server that
// answers with a hostile error body: no text of the body gets into the log of
// the launcher, the log of a step, the audit record, a step end or the finish.
func TestServerTextStaysOut(t *testing.T) {
	t.Parallel()

	text := handoff + "\x1b[2J\r\nforged" + strings.Repeat("A", 1<<16)
	want := "the server answered with the status 400 and an unknown code"
	hostile := answer(400, &protocol.Error{Code: text, Message: text, Supported: text})

	for _, tc := range []struct {
		name string
		set  func(f *fakeServer)
	}{
		{"open", func(f *fakeServer) { f.openAnswer = hostile }},
		{"renew", func(f *fakeServer) {
			f.assignment.Steps = []protocol.Step{step("one", "sleep", "0.3")}
			f.renew = func(int) *session.Response { return hostile }
		}},
		{"begin", func(f *fakeServer) { f.begin = func(string) *session.Response { return hostile } }},
		{"credentials", func(f *fakeServer) {
			f.assignment.Steps[0].Role = "tool"
			f.credentials = func(string) *session.Response { return hostile }
		}},
		{"log", func(f *fakeServer) { f.logAnswer = func(string, int) *session.Response { return hostile } }},
		{"end", func(f *fakeServer) { f.endAnswer = hostile }},
		{"finish", func(f *fakeServer) { f.finishAnswer = hostile }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("one", "echo", "hello"))
			tc.set(f)

			cfg := config(t, f)
			exit := run.Run(t.Context(), cfg.Config)

			f.mu.Lock()
			defer f.mu.Unlock()

			messages := cfg.messages.String()
			out := messages + fmt.Sprintf("%+v %+v %q %+v", f.finish, f.ends, f.logs, cfg.audit.calls)

			if strings.Contains(out, handoff) || strings.Contains(out, "forged") || strings.Contains(out, "AAAA") {
				t.Errorf("exit %d: the output holds text of the server: %.3000s", exit, out)
			}

			if !strings.Contains(messages, want) {
				t.Errorf("exit %d: the log does not hold %q: %.3000s", exit, want, messages)
			}
		})
	}
}
