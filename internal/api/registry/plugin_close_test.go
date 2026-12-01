package registry_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	apiregistry "opendustpan.org/opendustpan/internal/api/registry"
	"opendustpan.org/opendustpan/internal/registry/service"
)

// spyArchive is a checked archive that counts its Close calls. It sends through
// sendable and closes the real archive, so the spool file goes away.
type spyArchive struct {
	apiregistry.PluginSendable

	real   *service.PluginArchive
	closes *atomic.Int32
}

func (s spyArchive) Close() error {
	s.closes.Add(1)

	return s.real.Close()
}

// sendClosed sends the archive of p through the send-and-close step of the
// download route, with the archive passed through sendable and a spy that
// counts the Close calls. It returns the number of Close calls and reports
// whether the send aborted the connection (panic with http.ErrAbortHandler).
func sendClosed(
	t *testing.T, p publishedPlugin, w http.ResponseWriter,
	sendable func(*service.PluginArchive) apiregistry.PluginSendable,
) (int32, bool) {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, p.target, nil)
	r.SetPathValue("namespace", "acme")

	closes := &atomic.Int32{}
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

		err := p.f.handler.SendClosedPluginArchive(w, r, readerPrincipal(), p.file,
			func(a *service.PluginArchive) apiregistry.ClosablePluginSendable {
				return spyArchive{PluginSendable: sendable(a), real: a, closes: closes}
			})
		if err != nil {
			t.Fatalf("open the archive: %v", err)
		}
	}()

	return closes.Load(), aborted
}

// TestPluginRoutes_DownloadClosesArchive checks that the download closes the
// checked archive exactly once, so its spool file goes away: after a whole
// send, after a refused send (a digest that does not decode) and after a short
// send that aborts the connection. Each row fails when the deferred close of
// the send step is removed.
func TestPluginRoutes_DownloadClosesArchive(t *testing.T) {
	t.Parallel()

	t.Run("a whole send", func(t *testing.T) {
		t.Parallel()

		p := newPublishedPlugin(t)
		w := httptest.NewRecorder()

		closes, aborted := sendClosed(t, p, w, func(a *service.PluginArchive) apiregistry.PluginSendable { return a })

		if aborted || w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), p.archive) {
			t.Fatalf("answer = %d (aborted %t, %d bytes), want 200 and the archive", w.Code, aborted, w.Body.Len())
		}

		if closes != 1 {
			t.Fatalf("close calls = %d, want 1", closes)
		}
	})

	t.Run("a refused send", func(t *testing.T) {
		t.Parallel()

		p := newPublishedPlugin(t)
		w := httptest.NewRecorder()

		closes, aborted := sendClosed(t, p, w, func(a *service.PluginArchive) apiregistry.PluginSendable {
			return badDigestArchive{PluginArchive: a}
		})

		if aborted || w.Code != http.StatusInternalServerError {
			t.Fatalf("answer = %d (aborted %t), want 500", w.Code, aborted)
		}

		if closes != 1 {
			t.Fatalf("close calls = %d, want 1", closes)
		}
	})

	t.Run("a short send", func(t *testing.T) {
		t.Parallel()

		p := newPublishedPlugin(t)
		w := httptest.NewRecorder()

		closes, aborted := sendClosed(t, p, w, func(a *service.PluginArchive) apiregistry.PluginSendable {
			return shortArchive{Reader: bytes.NewReader(p.archive[:len(p.archive)/2]), a: a}
		})

		if !aborted {
			t.Fatalf("the short send ended as a whole answer (%d), want an abort", w.Code)
		}

		if closes != 1 {
			t.Fatalf("close calls = %d, want 1", closes)
		}
	})
}
