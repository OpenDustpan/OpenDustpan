package registry_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apiregistry "opendustpan.org/opendustpan/internal/api/registry"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// shortArchive is a checked archive whose reader ends before the stored size
// with no error, as a spool that lost bytes would.
type shortArchive struct {
	io.Reader

	a *service.PluginArchive
}

func (s shortArchive) SHA256() string { return s.a.SHA256() }

func (s shortArchive) Size() int64 { return s.a.Size() }

func (s shortArchive) Finish(ctx context.Context, sendErr error) { s.a.Finish(ctx, sendErr) }

// badDigestArchive is a checked archive whose SHA-256 does not decode.
type badDigestArchive struct{ *service.PluginArchive }

func (badDigestArchive) SHA256() string { return "not-hex-zz" }

// errDeadlineRefused is the failure of a writer that cannot set a write
// deadline for a reason other than http.ErrNotSupported.
var errDeadlineRefused = errors.New("the connection refused the write deadline")

// deadlineFailWriter is a response writer whose SetWriteDeadline fails with a
// plain error, as a connection that is closed or broken would.
type deadlineFailWriter struct{ *httptest.ResponseRecorder }

func (deadlineFailWriter) SetWriteDeadline(time.Time) error { return errDeadlineRefused }

// deadlineWriter is a response recorder that accepts a write deadline, as the
// writer of the production server does. A plain httptest.ResponseRecorder
// returns http.ErrNotSupported, and the send step refuses such a writer.
type deadlineWriter struct{ *httptest.ResponseRecorder }

func (deadlineWriter) SetWriteDeadline(time.Time) error { return nil }

// newDeadlineWriter returns a response recorder that accepts a write deadline.
func newDeadlineWriter() deadlineWriter {
	return deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
}

// readerPrincipal returns the principal of the subject reader, which holds the
// registry read action in the fixture.
func readerPrincipal() identity.Principal {
	var p identity.Principal

	p.Subject, p.Kind = "reader", identity.KindPerson

	return p
}

// sendWith sends the archive of p through the send step of the download route,
// with the archive passed through wrap. It reports whether the send aborted the
// connection (panic with http.ErrAbortHandler).
func sendWith(
	t *testing.T, p publishedPlugin, w http.ResponseWriter,
	wrap func(*service.PluginArchive) apiregistry.PluginSendable,
) bool {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, p.target, nil)
	r.SetPathValue("namespace", "acme")

	aborted := false

	func() {
		defer func() {
			v := recover()
			if v == nil {
				return
			}

			if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}

			aborted = true
		}()

		if err := p.f.handler.SendWrappedPluginArchive(w, r, readerPrincipal(), p.file, wrap); err != nil {
			t.Fatalf("open the archive: %v", err)
		}
	}()

	return aborted
}

// sendFailedEntries counts the failure entries of a plugin download of reader
// with the reason send-failed in the namespace acme.
func sendFailedEntries(t *testing.T, p publishedPlugin) int {
	t.Helper()

	return len(sendFailedEntryList(t, p))
}

// sendFailedEntryList returns the failure entries of a plugin download of
// reader with the reason send-failed in the namespace acme.
func sendFailedEntryList(t *testing.T, p publishedPlugin) []audit.Entry {
	t.Helper()

	page, err := p.f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var matched []audit.Entry

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Outcome == audit.OutcomeFailure && e.Reason == "send-failed" && e.Subject == "reader" &&
			e.Action == string(identity.ActionRegistryRead) {
			matched = append(matched, e)
		}
	}

	return matched
}

// wantPluginNamed fails the test when e does not name the plugin, the version,
// the OS and the arch of the published archive (linux_amd64).
func wantPluginNamed(t *testing.T, e audit.Entry) {
	t.Helper()

	if e.Version != providerVersion {
		t.Errorf("entry version = %q, want %q", e.Version, providerVersion)
	}

	want := map[string]string{"registry.plugin": pluginName, "registry.platform": "linux_amd64"}

	for _, c := range e.Changes {
		if v, ok := want[c.Key]; ok && c.New == v {
			delete(want, c.Key)
		}
	}

	if len(want) != 0 {
		t.Errorf("entry changes = %+v, missing %v", e.Changes, want)
	}
}

// TestPluginRoutes_ShortSendAborts sends an archive whose reader returns fewer
// bytes than the stored size and no error. The send step aborts the connection
// and writes the failure entry of the send. It fails when the short-write guard
// (the compare of the bytes sent with the stored size) is removed: the send then
// ends as a whole answer with no entry.
func TestPluginRoutes_ShortSendAborts(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	w := newDeadlineWriter()

	aborted := sendWith(t, p, w, func(a *service.PluginArchive) apiregistry.PluginSendable {
		return shortArchive{Reader: bytes.NewReader(p.archive[:len(p.archive)/2]), a: a}
	})

	if !aborted {
		t.Fatalf("the short send ended as a whole answer (%d, %d bytes), want an abort", w.Code, w.Body.Len())
	}

	matched := sendFailedEntryList(t, p)
	if len(matched) != 1 {
		t.Fatalf("send-failed entries = %d, want 1", len(matched))
	}

	// The scenario "Blob read failure stopped": the entry names the plugin, the
	// version, the OS and the arch.
	wantPluginNamed(t, matched[0])
}

// TestPluginRoutes_WriteDeadlineErrorRefused sends an archive through a writer
// whose SetWriteDeadline fails with a plain error (not http.ErrNotSupported).
// The send step answers 500, sends no archive byte and writes the failure entry
// of the send. It fails when the error branch of the write deadline is removed:
// the send then gives 200 and the archive with no deadline.
func TestPluginRoutes_WriteDeadlineErrorRefused(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	rec := httptest.NewRecorder()

	aborted := sendWith(t, p, deadlineFailWriter{ResponseRecorder: rec},
		func(a *service.PluginArchive) apiregistry.PluginSendable { return a })

	if aborted || rec.Code != http.StatusInternalServerError {
		t.Fatalf("answer = %d (aborted %t), want 500", rec.Code, aborted)
	}

	if bytes.Contains(rec.Body.Bytes(), p.archive) || rec.Header().Get("Digest") != "" {
		t.Fatal("the refusal holds archive bytes or a digest header")
	}

	if bytes.Contains(rec.Body.Bytes(), []byte(errDeadlineRefused.Error())) {
		t.Fatalf("the answer holds the text of the cause: %s", rec.Body.String())
	}

	if n := sendFailedEntries(t, p); n != 1 {
		t.Fatalf("send-failed entries = %d, want 1", n)
	}
}

// TestPluginRoutes_WriteDeadlineNotSupportedRefused sends an archive through a
// writer that returns http.ErrNotSupported for the write deadline. The send step
// fails closed: it answers 500, sends no archive byte and writes the failure
// entry of the send, so a slow client never holds a send with no time limit. It
// fails when the send continues after http.ErrNotSupported.
func TestPluginRoutes_WriteDeadlineNotSupportedRefused(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	rec := httptest.NewRecorder()

	aborted := sendWith(t, p, rec, func(a *service.PluginArchive) apiregistry.PluginSendable { return a })

	if aborted || rec.Code != http.StatusInternalServerError {
		t.Fatalf("answer = %d (aborted %t), want 500", rec.Code, aborted)
	}

	if bytes.Contains(rec.Body.Bytes(), p.archive) || rec.Header().Get("Digest") != "" {
		t.Fatal("the refusal holds archive bytes or a digest header")
	}

	matched := sendFailedEntryList(t, p)
	if len(matched) != 1 {
		t.Fatalf("send-failed entries = %d, want 1", len(matched))
	}

	wantPluginNamed(t, matched[0])
}

// TestPluginRoutes_UndecodableDigestRefused sends an archive whose SHA-256 does
// not decode as hex, as hostile input at the send step. The step answers 500,
// sends no archive byte and writes the failure entry of the send. It fails when
// the decode check is removed, and when its entry is removed.
func TestPluginRoutes_UndecodableDigestRefused(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	w := newDeadlineWriter()

	aborted := sendWith(t, p, w, func(a *service.PluginArchive) apiregistry.PluginSendable {
		return badDigestArchive{PluginArchive: a}
	})

	if aborted || w.Code != http.StatusInternalServerError {
		t.Fatalf("answer = %d (aborted %t), want 500", w.Code, aborted)
	}

	if bytes.Contains(w.Body.Bytes(), p.archive) || w.Header().Get("Digest") != "" {
		t.Fatal("the refusal holds archive bytes or a digest header")
	}

	if n := sendFailedEntries(t, p); n != 1 {
		t.Fatalf("send-failed entries = %d, want 1", n)
	}
}
