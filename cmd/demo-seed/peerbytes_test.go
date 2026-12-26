package main

import (
	"crypto/rand"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/defaultlog/defaultlogtest"
)

// TestTheBinaryWritesNoBytesOfThePeer runs the built binary against a server that
// sends the admin token back after its answer. The binary takes its server only as an
// argument, so it reaches the test server as its HTTP proxy.
func TestTheBinaryWritesNoBytesOfThePeer(t *testing.T) {
	t.Parallel()

	token := "fake-" + rand.Text()
	url := defaultlogtest.EchoServer(t, func(string, string) (int, string) { return http.StatusCreated, "{}" })

	dir := buildBinary(t)

	if !defaultlogtest.Repeat(func() bool {
		stderr := runBinary(t, exec.CommandContext(t.Context(), "./demo-seed", "-url", "http://seed.invalid"), dir,
			tokenEnvVar+"="+token, "HTTP_PROXY="+url)
		if strings.Contains(stderr, token) {
			t.Fatalf("standard error holds the token: %s", stderr)
		}

		return strings.Contains(stderr, defaultlog.Message)
	}) {
		t.Error("standard error holds no record of the line")
	}
}
