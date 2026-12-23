//go:build e2e

package e2e_test

import (
	"context"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// checkUnitStatesGuide runs the guide while the manual lock keeps the job queued.
func checkUnitStatesGuide(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	const page = "docs/guides/unit-states.md"

	commands, err := e2e.CollectCommands(repoRoot(t), []string{page})
	if err != nil {
		t.Fatalf("read %s: %v", page, err)
	}

	if len(commands) != 1 {
		t.Fatalf("%s has %d commands, want 1", page, len(commands))
	}

	command := strings.TrimSpace(commands[0].Text())
	if command != `printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- "$SERVER`+unitsRoute+`?state=queued"` {
		t.Fatalf("%s: want the inventory request with the queued filter", page)
	}

	out := runAgentDocsCommand(ctx, t, env, command)
	answer := splitAgentDocsAnswer(t, page, out)

	if answer.status != "200" {
		t.Fatalf("%s: status %s, want 200", page, answer.status)
	}

	if err := checkQueuedAndLocked(answer.body); err != nil {
		t.Fatal(err)
	}
}
