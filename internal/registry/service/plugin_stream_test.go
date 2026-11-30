package service_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/blob/blobfault"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

// errInjectedDisk is the failure of a blob read in these tests. Its text must
// never reach an audit entry or an answer.
var errInjectedDisk = errors.New("injected disk failure at /srv/secret/path")

// errAuditHostDown is the failure of an audit append in these tests. Its text
// must never reach a log or an answer.
var errAuditHostDown = errors.New("audit store is down at host db-1")

// errBrokenPipe is the failure of a send in these tests. Its text must never
// reach an audit entry.
var errBrokenPipe = errors.New("write tcp 192.0.2.7:443: broken pipe")

// streamData returns the archive bytes of the stream tests.
func streamData() []byte {
	return []byte("plugin archive bytes of aws-extra, long enough to cut in two")
}

// cutBlobs is a blob store whose reads fail after n bytes with errInjectedDisk.
type cutBlobs struct {
	blob.Store

	n int
}

func (c cutBlobs) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	r, err := c.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get: %w", err)
	}

	return &cutReader{Reader: io.MultiReader(io.LimitReader(r, int64(c.n)), failReader{}), Closer: r}, nil
}

// cutReader reads the first bytes of a blob, then fails.
type cutReader struct {
	io.Reader
	io.Closer
}

// failReader fails every read with errInjectedDisk.
type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errInjectedDisk }

// dlWithFaults returns an environment whose service reads the blob store
// through a blobfault wrapper that applies faults.
func dlWithFaults(t *testing.T, faults ...blobfault.Fault) (*dlEnv, *blobfault.Store) {
	t.Helper()

	var fault *blobfault.Store

	e := dlNew(t, func(inner blob.Store) blob.Store {
		s, err := blobfault.New(inner, faults...)
		if err != nil {
			t.Fatalf("blobfault: %v", err)
		}

		fault = s

		return s
	})

	if fault == nil {
		t.Fatal("the blob store wrapper was not called")
	}

	return e, fault
}

// TestPluginDownload_StreamIntegrityAndAudit checks the stream: a missing blob,
// a failing blob read, a failing audit write, a failing send, and the audit
// entry of each outcome with the plugin, the version, the OS and the arch.
func TestPluginDownload_StreamIntegrityAndAudit(t *testing.T) {
	t.Parallel()

	t.Run("guard: a missing blob sends no byte and writes a failure entry", testStreamMissingBlob)
	t.Run("guard: a blob read that fails in the copy sends no byte and writes a failure entry", testStreamCutRead)
	t.Run("guard: a failing Get of the blob store sends no byte and writes a failure entry", testStreamFailingGet)
	t.Run("guard: a stalled blob read ends with the context and sends no byte", testStreamStalledRead)
	t.Run("guard: a canceled context stops the copy and sends no byte", testStreamCanceled)
	t.Run("guard: a failed audit write refuses the download and sends no byte", testStreamAuditDown)
	t.Run("a refusal stays a refusal when its audit write fails", testStreamRefusalAuditDown)
	t.Run("guard: a failed send is recorded once through Finish", testStreamFailedSend)
	t.Run("the success entry is written before the first byte", testStreamSuccessFirst)
}

func testStreamMissingBlob(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindPlugin, streamData())
	dlDropBlob(t, e, acme, rel.Archives[0].SHA256)

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if !errors.Is(err, service.ErrArchiveMissing) {
		t.Fatalf("open = %v, want ErrArchiveMissing", err)
	}

	en := dlOnlyEntry(t, e)
	if en.Outcome != audit.OutcomeFailure || en.Reason != "blob-missing" || en.Version != dlVersion ||
		dlChange(en, "registry.plugin") != dlName || dlChange(en, "registry.platform") != dlPlatform {
		t.Fatalf("entry = %+v", en)
	}
}

func testStreamCutRead(t *testing.T) {
	t.Parallel()

	data := streamData()
	e := dlNew(t, func(inner blob.Store) blob.Store { return cutBlobs{Store: inner, n: len(data) / 2} })
	dlSeed(t, e, registry.KindPlugin, data)

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if err == nil || errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("open = %v, want a read failure", err)
	}

	en := dlOnlyEntry(t, e)
	if en.Outcome != audit.OutcomeFailure || en.Reason != "blob-read-failed" || en.Version != dlVersion ||
		dlChange(en, "registry.plugin") != dlName || dlChange(en, "registry.platform") != dlPlatform {
		t.Fatalf("entry = %+v", en)
	}

	// The text of the blob store never reaches the entry or the answer.
	for _, text := range []string{"/srv/secret/path", "injected disk failure"} {
		if contains(fmt.Sprintf("%+v", en), text) {
			t.Fatalf("entry holds %q: %+v", text, en)
		}

		if contains(err.Error(), text) {
			t.Fatalf("the error holds %q: %v", text, err)
		}
	}
}

func testStreamFailingGet(t *testing.T) {
	t.Parallel()

	e, fault := dlWithFaults(t, blobfault.Fault{
		Method: "Get", Call: 1, Kind: blobfault.KindFail, Err: errInjectedDisk, Delay: 0,
	})
	dlSeed(t, e, registry.KindPlugin, streamData())

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if err == nil || errors.Is(err, service.ErrArchiveMissing) || contains(err.Error(), "secret") {
		t.Fatalf("open = %v, want a read failure with no store text", err)
	}

	if fault.Calls("Get") != 1 {
		t.Fatalf("Get calls = %d, want 1", fault.Calls("Get"))
	}

	en := dlOnlyEntry(t, e)
	if en.Outcome != audit.OutcomeFailure || en.Reason != "blob-read-failed" ||
		contains(fmt.Sprintf("%+v", en), "secret") {
		t.Fatalf("entry = %+v", en)
	}
}

func testStreamStalledRead(t *testing.T) {
	t.Parallel()

	e, fault := dlWithFaults(t, blobfault.Fault{Method: "Get", Call: 1, Kind: blobfault.KindStall, Err: nil, Delay: 0})
	dlSeed(t, e, registry.KindPlugin, streamData())

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	// The stream starts with a live context, so the Get of the blob store
	// stalls. The stall ends only with the context: a stream that ignores the
	// context never returns, and the test times out.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct {
		got *service.PluginArchive
		err error
	}

	done := make(chan result, 1)

	go func() {
		got, streamErr := e.svc.StreamPluginArchive(ctx, e.caller, ref)
		done <- result{got: got, err: streamErr}
	}()

	// The fault counts the Get before it stalls, so after this loop the stream
	// is inside the stalled read or on its way into it, and it cannot return
	// before the cancel.
	for fault.Calls("Get") == 0 {
		runtime.Gosched()
	}

	select {
	case r := <-done:
		t.Fatalf("the stream returned during a stalled read: %v", r.err)
	default:
	}

	if n := len(dlEntries(e)); n != 0 {
		t.Fatalf("entries during the stall = %d, want 0", n)
	}

	cancel()

	r := <-done

	dlNoBytes(t, r.got)

	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("stream = %v, want context.Canceled", r.err)
	}

	if en := dlOnlyEntry(t, e); en.Outcome != audit.OutcomeFailure || en.Reason != "blob-read-failed" {
		t.Fatalf("entry = %+v", en)
	}
}

func testStreamCanceled(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, streamData())

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, err := e.svc.StreamPluginArchive(ctx, e.caller, ref)

	dlNoBytes(t, got)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stream = %v, want context.Canceled", err)
	}

	if en := dlOnlyEntry(t, e); en.Outcome != audit.OutcomeFailure {
		t.Fatalf("entry = %+v", en)
	}
}

func testStreamAuditDown(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, streamData())
	e.aud.err = errAuditHostDown

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if err == nil || contains(err.Error(), "db-1") {
		t.Fatalf("open = %v, want a failure with no audit store text", err)
	}

	if *e.failures == 0 || contains(e.logs.String(), "db-1") {
		t.Fatalf("failures = %d, logs = %q", *e.failures, e.logs.String())
	}
}

func testStreamRefusalAuditDown(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	e.aud.err = errAuditHostDown

	req := dlRequest(acme)
	req.Version = "../1"

	_, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, req)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve = %v, want ErrNotFound", err)
	}

	if *e.failures == 0 || contains(e.logs.String(), "db-1") {
		t.Fatalf("failures = %d, logs = %q", *e.failures, e.logs.String())
	}
}

func testStreamFailedSend(t *testing.T) {
	t.Parallel()

	data := streamData()
	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, data)

	got, err := dlOpen(t, e, dlRequest(acme))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	// A send that works adds no entry.
	got.Finish(context.Background(), nil)

	if n := len(dlEntries(e)); n != 1 {
		t.Fatalf("entries after a good send = %d, want 1", n)
	}

	// The copy fails after the check: here the spool is closed under the reader.
	if err = got.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, readErr := io.ReadAll(got); readErr == nil {
		t.Fatal("a read of a closed archive worked")
	}

	got.Finish(context.Background(), errBrokenPipe)
	got.Finish(context.Background(), errBrokenPipe)

	all := dlEntries(e)
	if len(all) != 2 {
		t.Fatalf("entries = %d, want the success entry and one failure entry", len(all))
	}

	checkSendFailedEntry(t, all[1], data)

	// Close is idempotent.
	if err = got.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

// checkSendFailedEntry checks the failure entry of a failed send of data.
func checkSendFailedEntry(t *testing.T, en audit.Entry, data []byte) {
	t.Helper()

	if en.Outcome != audit.OutcomeFailure || en.Reason != "send-failed" || en.Version != dlVersion ||
		dlChange(en, "registry.plugin") != dlName || dlChange(en, "registry.platform") != dlPlatform ||
		dlChange(en, "registry.archiveSha256") != hashOf(data) || contains(fmt.Sprintf("%+v", en), "192.0.2.7") {
		t.Fatalf("failure entry = %+v", en)
	}
}

func testStreamSuccessFirst(t *testing.T) {
	t.Parallel()

	data := streamData()
	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, data)

	got, err := dlOpen(t, e, dlRequest(acme))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	defer closeQuietly(got)

	// The success entry names the principal, the namespace, the plugin, the
	// version, the platform and the SHA-256 of the archive.
	en := dlOnlyEntry(t, e)
	if en.Outcome != audit.OutcomeSuccess || en.Subject != subject || en.Namespace != acme ||
		en.Action != string(identity.ActionRegistryRead) || en.Version != dlVersion ||
		dlChange(en, "registry.plugin") != dlName || dlChange(en, "registry.platform") != dlPlatform ||
		dlChange(en, "registry.archiveSha256") != hashOf(data) {
		t.Fatalf("success entry = %+v", en)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
