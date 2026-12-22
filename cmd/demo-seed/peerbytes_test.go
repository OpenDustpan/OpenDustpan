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

	stderr := defaultlogtest.Run(t, defaultlogtest.Build(t), []string{tokenEnvVar + "=" + token}, "-url", url)
	if strings.Contains(stderr, token) || !strings.Contains(stderr, defaultlog.Message) {
		t.Errorf("standard error holds the token or no record of the line: %s", stderr)
	}
}
