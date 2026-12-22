package main

import (
	goversion "go/version"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestDockerfileGoVersion compares the Go images of the Dockerfile with go.mod.
// The official Go image downloads no other toolchain, so an image with an older
// Go than go.mod cannot build the server.
func TestDockerfileGoVersion(t *testing.T) {
	t.Parallel()

	mod := regexp.MustCompile(`(?m)^go (\S+)`).FindSubmatch(readRepoFile(t, "go.mod"))
	if mod == nil {
		t.Fatal("go.mod has no go line")
	}

	want := "go" + string(mod[1])

	images := regexp.MustCompile(`(?mi)^FROM\s.*\bgolang\b.*$`).FindAll(readRepoFile(t, "Dockerfile"), -1)
	if len(images) == 0 {
		t.Fatal("the Dockerfile has no stage from a golang image")
	}

	tag := regexp.MustCompile(`golang:(\d+\.\d+\.\d+)-`)

	for _, line := range images {
		m := tag.FindSubmatch(line)
		if m == nil {
			t.Errorf("%q names no full Go version", line)

			continue
		}

		if have := "go" + string(m[1]); goversion.Compare(have, want) < 0 {
			t.Errorf("%q has %s, and go.mod needs %s. Change the tag in the Dockerfile.", line, have, want)
		}
	}
}

func readRepoFile(t *testing.T, name string) []byte {
	t.Helper()

	path := filepath.Join(repoRoot(t), name)

	data, err := os.ReadFile(path) //nolint:gosec // A fixed name of a repository file.
	if err != nil {
		t.Fatal(err)
	}

	return data
}
