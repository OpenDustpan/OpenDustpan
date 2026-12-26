package main

import (
	"crypto/rand"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/defaultlog/defaultlogtest"
)

// TestTheBinaryWritesNoBytesOfThePeer runs the built binary against a server that
// sends the admin token back after its answer.
func TestTheBinaryWritesNoBytesOfThePeer(t *testing.T) {
	t.Parallel()

	token := "fake-" + rand.Text()
	url := defaultlogtest.EchoServer(t, func(string, string) (int, string) { return http.StatusCreated, "{}" })

	bin := defaultlogtest.Build(t)

	if !defaultlogtest.Repeat(func() bool {
		stderr := defaultlogtest.Run(t, bin, []string{tokenEnvVar + "=" + token}, "-url", url)
		if strings.Contains(stderr, token) {
			t.Fatalf("standard error holds the token: %s", stderr)
		}

		return strings.Contains(stderr, defaultlog.Message)
	}) {
		t.Error("standard error holds no record of the line")
	}
}
