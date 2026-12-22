package main

import (
	"crypto/rand"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/defaultlog/defaultlogtest"
)

// TestACommandWritesNoBytesOfThePeer runs a command of the built binary against a
// server that sends the admin token back after its answer.
func TestACommandWritesNoBytesOfThePeer(t *testing.T) {
	t.Parallel()

	const id = "bkp-aaaaaaaaaaaaaaaaaaaa"

	token := "fake-" + rand.Text()
	url := defaultlogtest.EchoServer(t, func(method, _ string) (int, string) {
		if method == http.MethodPost {
			return http.StatusAccepted, `{"id":"` + id + `"}`
		}

		return http.StatusOK, `{"id":"` + id + `","state":"failed","error":"no target"}`
	})

	stderr := defaultlogtest.Run(t, defaultlogtest.Build(t), []string{"DUSTPAN_ADMIN_TOKEN=" + token},
		"backup", "--server", url)
	if strings.Contains(stderr, token) || !strings.Contains(stderr, defaultlog.Message) {
		t.Errorf("standard error holds the token or no record of the line: %s", stderr)
	}
}
