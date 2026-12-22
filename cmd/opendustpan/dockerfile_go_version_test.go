package main

import (
	goversion "go/version"
	"io/fs"
	"os"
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

	text := regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAll(readRepoFile(t, "Dockerfile"), nil)

	images := regexp.MustCompile(`\bgolang\b\S*`).FindAll(text, -1)
	if len(images) == 0 {
		t.Fatal("the Dockerfile has no golang image")
	}

	tag := regexp.MustCompile(`^golang:(\d+\.\d+(?:\.\d+|rc\d+)?)(?:[-@].*)?$`)

	for _, image := range images {
		m := tag.FindSubmatch(image)
		if m == nil {
			t.Errorf("the image %q has no Go version in its tag. Write the version in the Dockerfile.", image)

			continue
		}

		if have := "go" + string(m[1]); goversion.Compare(have, want) < 0 {
			t.Errorf("the image %q has %s, and go.mod needs %s. Change the tag in the Dockerfile.", image, have, want)
		}
	}
}

func readRepoFile(t *testing.T, name string) []byte {
	t.Helper()

	data, err := fs.ReadFile(os.DirFS(repoRoot(t)), name)
	if err != nil {
		t.Fatal(err)
	}

	return data
}
