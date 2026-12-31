package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/logsink/file"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// startEntryWithEnv answers the start entry that serve writes for env with
// the start checks of serve.
func startEntryWithEnv(t *testing.T, env map[string]string) audit.Entry {
	t.Helper()

	var (
		f     serveFlags
		store recordingServerStore
	)

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := f.register(fs); err != nil {
		t.Fatalf("register: %v", err)
	}

	lookup := func(name string) (string, bool) {
		value, ok := env[name]

		return value, ok
	}

	if err := f.resolveLayers(fs, lookup); err != nil {
		t.Fatalf("resolveLayers: %v", err)
	}

	f.instanceID = "ins-aaaaaaaaaaaaaaaaaaaa"

	if err := f.writeStartEntry(t.Context(), &store); err != nil {
		t.Fatalf("writeStartEntry: %v", err)
	}

	return store.entry
}

// readSink reads the audit sink file at path through a root of its directory.
func readSink(t *testing.T, path string) []byte {
	t.Helper()

	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatalf("open the sink directory: %v", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the sink directory: %v", closeErr)
		}
	}()

	raw, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatalf("read the file audit sink: %v", err)
	}

	return raw
}

// TestAuditSinkNeverShowsASentinel writes the start entry with a sentinel in
// each secret variable of the environment to a file audit sink through the
// audit shipper. It proves that the sink receives no sentinel, no last eight
// characters of one and no hash of one. The shipper uses a fixed clock, so the
// test waits for no wall-clock time.
func TestAuditSinkNeverShowsASentinel(t *testing.T) {
	t.Parallel()

	env := map[string]string{}
	for _, name := range environmentSecrets(t) {
		env[name] = marker(name)
	}

	entry := startEntryWithEnv(t, env)

	ns := namespace.Namespace{
		CreatedAt:           time.Unix(0, 0),
		ID:                  namespace.NewID(),
		Name:                "acme",
		PrimaryInstallation: "eu-west",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     1,
	}

	entry.Namespace = ns.Name
	entry.Sequence = 1
	entry.FenceVersion = 1

	feed := &oneEntryFeed{ns: ns, entry: entry}

	sinkPath := filepath.Join(t.TempDir(), "audit.jsonl")

	sink, err := file.Open(sinkPath)
	if err != nil {
		t.Fatalf("open the file audit sink: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := sink.Close(); closeErr != nil {
			t.Errorf("close the file audit sink: %v", closeErr)
		}
	})

	shipper, err := audit.NewShipper(audit.ShipperConfig{
		Feed:          feed,
		Namespaces:    feed,
		Logger:        nil,
		OnShipped:     nil,
		OnFailure:     nil,
		OnSkipped:     nil,
		OnLag:         nil,
		OnLagEntries:  nil,
		Now:           func() time.Time { return time.Unix(0, 0) },
		Sinks:         []audit.ShipSink{{Sink: sink, Name: sinkKindFile, Kind: sinkKindFile, Interval: time.Hour}},
		InstanceID:    "",
		Leases:        nil,
		LeaseTTL:      0,
		RenewInterval: 0,
	})
	if err != nil {
		t.Fatalf("new audit shipper: %v", err)
	}

	if shipErr := shipper.ShipOnce(t.Context()); shipErr != nil {
		t.Fatalf("ship the start entry: %v", shipErr)
	}

	shipped := string(readSink(t, sinkPath))

	if !strings.Contains(shipped, `"key":"DUSTPAN_ADMIN_TOKEN"`) {
		t.Fatalf("the audit sink did not receive the start entry: %s", shipped)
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
