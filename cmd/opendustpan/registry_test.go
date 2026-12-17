package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRegistryHelp(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"list", "show", "deprecate", "yank", "revoke"} {
		var stdout, stderr bytes.Buffer
		err := run(t.Context(), []string{"registry", "release", verb, "--help"}, &stdout, &stderr)
		if err != nil || !strings.Contains(stderr.String(), "-namespace") {
			t.Fatalf("help for %s: %s %v", verb, stderr.String(), err)
		}
		if verb == "list" && !strings.Contains(stderr.String(), "-include") {
			t.Fatal("missing --include")
		}
	}
}

func TestRegistryKeysListHelp(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	err := run(t.Context(), []string{"registry", "keys", "list", "--help"}, &stdout, &stderr)
	if err != nil || !strings.Contains(stderr.String(), "-namespace") {
		t.Fatalf("help for keys list: %s %v", stderr.String(), err)
	}
}
