package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAuditSinkNeverShowsASentinel starts a server with a sentinel in each
// secret variable of the environment and a file audit sink. It proves that the
// start entry that the sink receives holds no sentinel, no last eight
// characters of one and no hash of one.
func TestAuditSinkNeverShowsASentinel(t *testing.T) {
	setServeEnv(t, testKeyBase64())
	t.Setenv("DUSTPAN_LOG_LEVEL", "info")

	for _, name := range environmentSecrets(t) {
		t.Setenv(name, marker(name))
	}

	dir := t.TempDir()
	sinkPath := filepath.Join(dir, "audit.jsonl")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var logs lockedBuffer

	done := make(chan error, 1)

	go func() {
		done <- serve(ctx, []string{
			"--database", "sqlite:" + filepath.Join(dir, "dustpan.db"),
			"--listen", "127.0.0.1:0",
			"--audit-sink", "file:" + sinkPath,
		}, &logs)
	}()

	waitListening(t, &logs, done)

	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()

	var shipped string

	for {
		raw, err := os.ReadFile(sinkPath)
		if err == nil && strings.Contains(string(raw), `"key":"DUSTPAN_ADMIN_TOKEN"`) {
			shipped = string(raw)

			break
		}

		select {
		case <-time.After(100 * time.Millisecond):
		case err := <-done:
			t.Fatalf("serve stopped before it shipped the start entry: %v\n%s", err, logs.String())
		case <-deadline.C:
			t.Fatal("the audit sink did not receive the start entry in time")
		}
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}

	for _, name := range environmentSecrets(t) {
		if form := leak(shipped, marker(name)); form != "" {
			t.Errorf("the audit sink holds %s of %s", form, name)
		}
	}
}

// TestAuditSinkRefusalHidesSentinel sends each wrong sink spec to the open of
// the audit sinks. The error names the setting and the reason, never the spec
// or a part or the hash of it.
func TestAuditSinkRefusalHidesSentinel(t *testing.T) {
	t.Parallel()

	for _, spec := range badSinks() {
		_, err := openTestSinks(t, []string{spec}, envOf(map[string]string{
			"DUSTPAN_AUDIT_WEBHOOK_SECRET": "s3cret",
		}))
		if err == nil {
			t.Errorf("open %q: got no error, want a refusal", spec)

			continue
		}

		if form := leak(err.Error(), usageCanary); form != "" {
			t.Errorf("the error for %q holds %s of the spec: %v", spec, form, err)
		}
	}
}
