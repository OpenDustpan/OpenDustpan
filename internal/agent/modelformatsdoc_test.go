package agent_test

import (
	"os"
	"regexp"
	"testing"

	"opendustpan.org/opendustpan/internal/agent"
)

// TestModelFormatsGuide_ExamplesParse parses each JSON example of the guide
// as a connection document.
func TestModelFormatsGuide_ExamplesParse(t *testing.T) {
	t.Parallel()

	page, err := os.ReadFile("../../docs/guides/agent-model-formats.md")
	if err != nil {
		t.Fatalf("ReadFile() = %v", err)
	}

	blocks := regexp.MustCompile("(?s)```json\n(.*?)```").FindAllSubmatch(page, -1)
	if len(blocks) < 3 {
		t.Fatalf("the guide has %d JSON examples, want at least 3", len(blocks))
	}

	for i, b := range blocks {
		if _, err := agent.ParseConnectionSpec(b[1]); err != nil {
			t.Fatalf("example %d: ParseConnectionSpec() = %v", i+1, err)
		}
	}
}
